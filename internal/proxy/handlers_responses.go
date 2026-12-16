package proxy

import (
	"bytes"
	"context"
	"encoding/json"
	"lmtools/internal/constants"
	"lmtools/internal/core"
	"lmtools/internal/logger"
	"net/http"
	"strings"
)

func (s *Server) parseOpenAIResponsesRequest(r *http.Request) (*OpenAIResponsesRequest, []byte, error) {
	var req OpenAIResponsesRequest
	body, err := s.decodeEndpointRequestWithDisposition(r, &req, "preserved for direct OpenAI passthrough, ignored by converted providers")
	if err != nil {
		return nil, nil, err
	}
	if err := validateParsedOpenAIResponsesRequest(&req); err != nil {
		return nil, nil, err
	}
	return &req, body, nil
}

// Accept inline history and local tools. Reject shared server state.
func statelessResponse(req *OpenAIResponsesRequest) bool {
	if req.PreviousResponseID != "" || req.Conversation != nil || req.Prompt != nil ||
		responsesBackgroundRequested(req) || (req.Store != nil && *req.Store) {
		return false
	}
	items, _ := req.Input.([]any)
	for _, raw := range items {
		if item, ok := raw.(map[string]any); ok && item["type"] == "item_reference" {
			return false
		}
	}
	for _, tool := range req.Tools {
		if tool["type"] != "function" && tool["type"] != "custom" {
			return false
		}
	}
	return true
}

func (s *Server) handleOpenAIResponses(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	log := logger.From(ctx)
	log.Infof("%s %s | OpenAI responses endpoint", r.Method, r.URL.Path)

	if r.Method != http.MethodPost {
		s.sendOpenAIError(w, ErrTypeInvalidRequest, "Method not allowed", "method_not_allowed", http.StatusMethodNotAllowed)
		return
	}

	responsesReq, responsesRawBody, err := s.parseOpenAIResponsesRequest(r)
	if err != nil {
		log.Errorf("Failed to parse request: %s", err)
		s.sendOpenAIRequestError(w, err)
		return
	}
	if s.config.ClientAPI != "" {
		if !statelessResponse(responsesReq) {
			s.sendOpenAIError(w, ErrTypeInvalidRequest, "stored responses and server resources are disabled", "permission_error", http.StatusForbidden)
			return
		}
		responsesReq.Store = new(bool)
	}
	loggedTools := responsesRequestTools(responsesReq)
	info := endpointRequestInfo{
		Model:     responsesReq.Model,
		Stream:    responsesReq.Stream,
		ToolCount: len(loggedTools),
		Tools:     loggedTools,
	}
	logEndpointRequest(ctx, info)

	route, routeErr := s.resolveEndpointRoute(ctx, info.Model)
	if routeErr != nil {
		if routeErr.Kind == endpointRouteAuthError {
			s.sendOpenAIError(w, ErrTypeAuthentication, routeErr.Message, "unauthorized", http.StatusUnauthorized)
			return
		}
		s.sendOpenAIError(w, ErrTypeInvalidRequest, routeErr.Message, "configuration_error", http.StatusInternalServerError)
		return
	}
	responsesReq.Model = route.MappedModel

	if s.useDirectResponsesForModel(route.MappedModel) {
		responsesRawBody, err = s.prepareResponsesPassthroughRequestBody(ctx, responsesRawBody, route.MappedModel, route.MappedModel != route.OriginalModel)
		if err != nil {
			log.Errorf("Failed to prepare Responses passthrough request: %v", err)
			s.sendOpenAIError(w, ErrTypeServer, "Failed to prepare upstream request", "upstream_request_error", http.StatusInternalServerError)
			return
		}
		s.forwardOpenAIResponsesDirectly(w, r, responsesReq, responsesRawBody, route.OriginalModel)
		return
	}

	warnOpenAIResponsesRequestDropsForTarget(ctx, responsesReq, route.Provider, route.MappedModel, s.useLegacyArgo())
	typed, err := OpenAIResponsesRequestToTyped(ctx, responsesReq)
	if err != nil {
		logger.From(ctx).Errorf("Failed to convert OpenAI responses request: %v", err)
		s.sendOpenAIError(w, ErrTypeInvalidRequest, err.Error(), "conversion_error", http.StatusBadRequest)
		return
	}
	typedCurrent := typed

	if responsesBackgroundRequested(responsesReq) {
		if responsesReq.Stream {
			s.sendOpenAIError(w, ErrTypeInvalidRequest, "background responses cannot be streamed by the compatibility layer", "", http.StatusBadRequest)
			return
		}
		s.handleConvertedOpenAIResponsesBackground(w, r, responsesReq, responsesRawBody, typedCurrent, route)
		return
	}

	stateCtx, typedWithState, err := s.prepareOpenAIResponsesStateForeground(ctx, responsesReq, responsesRawBody, typed)
	if err != nil {
		logger.From(ctx).Errorf("Failed to prepare OpenAI responses state: %v", err)
		s.sendOpenAIError(w, ErrTypeInvalidRequest, err.Error(), "state_error", http.StatusBadRequest)
		return
	}
	typed = typedWithState

	if responsesReq.Stream {
		s.handleConvertedOpenAIResponsesStream(w, r, responsesReq, typed, typedCurrent, stateCtx, route.Provider, route.MappedModel, route.OriginalModel)
		return
	}

	upstreamResp, err := s.forwardTypedAsAnthropic(ctx, typed, route.Provider, route.MappedModel, route.OriginalModel)
	if err != nil {
		s.sendProviderErrorAsOpenAI(ctx, w, route.Provider, err)
		return
	}
	registry := responseToolNameRegistryFromCoreTools(typed.Tools)
	resp := ConvertAnthropicResponseToOpenAIResponsesWithToolNameRegistry(upstreamResp, route.OriginalModel, registry)
	if err := s.commitOpenAIResponsesStateWithBlocks(ctx, stateCtx, responsesReq, typedCurrent, resp, route.OriginalModel, AnthropicBlocksToCoreWithToolNameRegistry(upstreamResp.Content, registry)); err != nil {
		logger.From(ctx).Errorf("Failed to save OpenAI responses state: %v", err)
		s.sendOpenAIError(w, ErrTypeServer, "Failed to save response state", "state_error", http.StatusInternalServerError)
		return
	}
	logger.DebugJSON(logger.From(ctx), "Sending OpenAI responses response", resp)
	_ = s.sendJSONResponse(ctx, w, resp)
}

// chatReasoningThroughAnthropic prepares a converted Responses request for
// the Anthropic request it is sent as. An OpenAI backend gets a Chat request
// converted from that one, and its Chat reasoning crosses as marked thinking.
func chatReasoningThroughAnthropic(typed TypedRequest, provider string) TypedRequest {
	if constants.NormalizeProvider(provider) == constants.ProviderOpenAI {
		typed.Messages = chatReasoningAsThinking(typed.Messages)
	}
	return typed
}

func (s *Server) forwardTypedAsAnthropic(ctx context.Context, typed TypedRequest, provider, mappedModel, originalModel string) (*AnthropicResponse, error) {
	typed.Stream = false
	if err := s.validateConvertedOpenAIChatToolSequence(typed, provider, mappedModel); err != nil {
		return nil, err
	}
	if s.useNativeArgoOpenAIChatRoute(provider, mappedModel) {
		stops := nonEmptyStopSequences(typed.Stop)
		openAIReq, err := renderTypedToOpenAIRequest(typed, typedRenderContext{Model: mappedModel, OpenAIChatCompatibilityTools: true})
		if err != nil {
			return nil, err
		}
		openAIReq.Model = mappedModel
		strippedStops := stripOpenAICompatibleStop(openAIReq)
		warnOpenAICompatibleStopSpecialProcessing(ctx, "Argo OpenAI", strippedStops)
		normalizeArgoOpenAIChatRequest(openAIReq)
		var openAIResp OpenAIResponse
		if err := s.doJSON(ctx, s.endpoints.ArgoOpenAI, openAIReq, s.configureArgoOpenAIRequest, &openAIResp, constants.ProviderArgo, "Argo OpenAI"); err != nil {
			return nil, err
		}
		enforceOpenAIResponseStops(&openAIResp, stops)
		return ConvertOpenAIToAnthropicWithToolNameRegistry(&openAIResp, originalModel, responseToolNameRegistryFromCoreTools(typed.Tools)), nil
	}
	typed = ensureResponsesAnthropicWireMaxTokens(typed, provider, mappedModel)
	anthReq, err := TypedToAnthropicRequest(chatReasoningThroughAnthropic(typed, provider), mappedModel)
	if err != nil {
		return nil, err
	}
	anthReq.Model = mappedModel
	s.filterArgoClaudeMetadata(ctx, provider, anthReq)
	return s.forwardAnthropicRequest(ctx, anthReq, provider, originalModel)
}

func (s *Server) sendOpenAIResponsesRequest(ctx context.Context, target responsesPassthroughTarget, reqBody *OpenAIResponsesRequest, rawBody []byte, stream bool) (*http.Response, error) {
	extraHeaders := map[string]string{}
	if stream {
		extraHeaders["Accept"] = "text/event-stream"
	}
	resp, _, err := s.sendProviderJSONRequest(ctx, providerJSONRequest{
		URL:          target.URL,
		Provider:     target.Provider,
		RequestName:  target.logName("responses"),
		Payload:      reqBody,
		RawBody:      rawBody,
		ExtraHeaders: extraHeaders,
		Configure:    target.Configure,
	})
	return resp, err
}

func (s *Server) forwardOpenAIResponsesDirectly(w http.ResponseWriter, r *http.Request, responsesReq *OpenAIResponsesRequest, rawBody []byte, originalModel string) {
	ctx := r.Context()
	log := logger.From(ctx)
	target, ok := s.responsesPassthroughTarget()
	if !ok {
		log.Errorf("Responses URL not configured")
		s.sendOpenAIError(w, ErrTypeServer, "Responses URL not configured", "configuration_error", http.StatusInternalServerError)
		return
	}
	if responsesReq.Stream {
		s.forwardOpenAIResponsesStreamDirectly(w, r, target, responsesReq, rawBody, originalModel)
		return
	}

	logName := target.logName("responses")
	resp, err := s.sendOpenAIResponsesRequest(ctx, target, responsesReq, rawBody, false)
	if err != nil {
		log.Errorf("%s request failed: %v", logName, err)
		s.sendOpenAIError(w, ErrTypeServer, "Upstream request failed", "upstream_error", http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()

	respBody, ok := s.readDirectProviderResponse(ctx, w, resp, target.Provider, logName)
	if !ok {
		return
	}

	visibleModel := clientVisibleCreatedResponsesModel(responsesReq.Model, originalModel)
	s.registerResponsesModelAliasFromBody(respBody, responsesReq.Model, visibleModel)
	body := rewriteResponsesBodyModel(respBody, visibleModel)
	body = append(bytes.TrimRight(body, "\n"), '\n')
	w.Header().Set("Content-Type", "application/json")
	logWireBytes(ctx, "WIRE CLIENT RESPONSE BODY", body)
	if _, err := w.Write(body); err != nil {
		log.Errorf("Failed to write %s response: %v", logName, err)
	}
}

func (s *Server) forwardOpenAIResponsesStreamDirectly(w http.ResponseWriter, r *http.Request, target responsesPassthroughTarget, responsesReq *OpenAIResponsesRequest, rawBody []byte, originalModel string) {
	ctx := r.Context()
	log := logger.From(ctx)
	resp, err := s.sendOpenAIResponsesRequest(ctx, target, responsesReq, rawBody, true)
	if err != nil {
		log.Errorf("%s streaming request failed: %v", target.logName("responses"), err)
		s.sendOpenAIError(w, ErrTypeServer, "Upstream request failed", "upstream_error", http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		body, _ := s.readErrorBody(resp)
		passthroughErrorResponse(ctx, w, target.Provider, resp.StatusCode, body)
		return
	}
	visibleModel := clientVisibleCreatedResponsesModel(responsesReq.Model, originalModel)

	setSSEHeaders(w)
	wroteAny := relayResponsesSSE(ctx, w, resp.Body, visibleModel, func(data string) string {
		return s.rewriteResponsesStreamData(data, responsesReq.Model, visibleModel)
	}, target.logName("responses"))
	if !wroteAny && downstreamStreamIsLive(ctx) {
		s.sendOpenAIError(w, ErrTypeServer, "Upstream stream produced no events", "upstream_error", http.StatusBadGateway)
	}
}

func (s *Server) rewriteResponsesStreamData(data, mappedModel, visibleModel string) string {
	if strings.TrimSpace(data) == OpenAIDoneMarker {
		return data
	}
	var decoded map[string]interface{}
	if err := json.Unmarshal([]byte(data), &decoded); err != nil {
		return data
	}
	changed := false
	if model, ok := decoded["model"]; ok && model != visibleModel {
		decoded["model"] = visibleModel
		changed = true
	}
	if id, ok := decoded["id"].(string); ok {
		s.registerResponsesModelAlias(id, mappedModel, visibleModel)
	}
	if response, ok := decoded["response"].(map[string]interface{}); ok {
		if model, ok := response["model"]; ok && model != visibleModel {
			response["model"] = visibleModel
			changed = true
		}
		if id, ok := response["id"].(string); ok {
			s.registerResponsesModelAlias(id, mappedModel, visibleModel)
		}
	}
	if !changed {
		return data
	}
	updated, err := json.Marshal(decoded)
	if err != nil {
		return data
	}
	return string(updated)
}

func rewriteResponsesBodyModel(body []byte, originalModel string) []byte {
	if originalModel == "" {
		return body
	}
	return rewriteTopLevelModel(body, originalModel, false)
}

func rewriteTopLevelModel(body []byte, model string, addIfMissing bool) []byte {
	var decoded map[string]json.RawMessage
	if err := json.Unmarshal(body, &decoded); err != nil || decoded == nil {
		return body
	}
	if _, ok := decoded["model"]; !ok && !addIfMissing {
		return body
	}
	encoded, err := json.Marshal(model)
	if err != nil || bytes.Equal(decoded["model"], encoded) {
		return body
	}
	decoded["model"] = encoded
	updated, err := json.Marshal(decoded)
	if err != nil {
		return body
	}
	return updated
}

func clientVisibleCreatedResponsesModel(mappedModel, originalModel string) string {
	mappedModel = strings.TrimSpace(mappedModel)
	originalModel = strings.TrimSpace(originalModel)
	if originalModel == "" {
		return mappedModel
	}
	return originalModel
}

func (s *Server) registerResponsesModelAliasFromBody(body []byte, mappedModel, visibleModel string) {
	var decoded map[string]interface{}
	if err := json.Unmarshal(body, &decoded); err != nil {
		return
	}
	if id, ok := decoded["id"].(string); ok {
		s.registerResponsesModelAlias(id, mappedModel, visibleModel)
	}
}

func (s *Server) registerResponsesModelAlias(responseID, mappedModel, visibleModel string) {
	responseID = strings.TrimSpace(responseID)
	mappedModel = strings.TrimSpace(mappedModel)
	visibleModel = strings.TrimSpace(visibleModel)
	if responseID == "" || mappedModel == "" || visibleModel == "" || mappedModel == visibleModel {
		return
	}
	s.responsesModelAliasMu.Lock()
	defer s.responsesModelAliasMu.Unlock()
	if s.responsesModelAliases == nil {
		s.responsesModelAliases = make(map[string]string)
	}
	s.responsesModelAliases[responseID] = visibleModel
}

func (s *Server) clientVisibleResponsesModel(responseID, upstreamModel string) string {
	responseID = strings.TrimSpace(responseID)
	upstreamModel = strings.TrimSpace(upstreamModel)
	if upstreamModel == "" {
		return upstreamModel
	}
	if responseID == "" {
		return upstreamModel
	}
	s.responsesModelAliasMu.RLock()
	alias := s.responsesModelAliases[responseID]
	s.responsesModelAliasMu.RUnlock()
	if alias != "" {
		return alias
	}
	return upstreamModel
}

func (s *Server) handleConvertedOpenAIResponsesStream(w http.ResponseWriter, r *http.Request, responsesReq *OpenAIResponsesRequest, typed TypedRequest, typedCurrent TypedRequest, stateCtx *openAIResponsesStateContext, provider, mappedModel, originalModel string) {
	ctx := r.Context()
	if err := s.validateConvertedOpenAIChatToolSequence(typed, provider, mappedModel); err != nil {
		s.sendProviderErrorAsOpenAI(ctx, w, provider, err)
		return
	}
	if s.useNativeArgoOpenAIChatRoute(provider, mappedModel) {
		openAIReq, err := renderTypedToOpenAIRequest(typed, typedRenderContext{Model: mappedModel, OpenAIChatCompatibilityTools: true})
		if err != nil {
			s.sendOpenAIError(w, ErrTypeInvalidRequest, err.Error(), "conversion_error", http.StatusBadRequest)
			return
		}
		openAIReq.Model = mappedModel
		openAIReq.Stream = true
		s.runAndCommitConvertedOpenAIResponsesStream(ctx, w, responsesReq, typedCurrent, stateCtx, provider, originalModel, typed, func(writer *responsesStreamWriter) (*OpenAIResponsesResponse, []core.Block, error) {
			return s.streamResponsesFromArgoOpenAIRequest(ctx, openAIReq, writer)
		})
		return
	}
	typed = ensureResponsesAnthropicWireMaxTokens(typed, provider, mappedModel)
	anthReq, err := TypedToAnthropicRequest(chatReasoningThroughAnthropic(typed, provider), mappedModel)
	if err != nil {
		s.sendOpenAIError(w, ErrTypeInvalidRequest, err.Error(), "conversion_error", http.StatusBadRequest)
		return
	}
	anthReq.Model = mappedModel
	s.filterArgoClaudeMetadata(ctx, provider, anthReq)
	anthReq.Stream = true

	s.runAndCommitConvertedOpenAIResponsesStream(ctx, w, responsesReq, typedCurrent, stateCtx, provider, originalModel, typed, func(writer *responsesStreamWriter) (*OpenAIResponsesResponse, []core.Block, error) {
		return s.streamResponsesFromProvider(ctx, anthReq, provider, originalModel, writer)
	})
}

func (s *Server) runAndCommitConvertedOpenAIResponsesStream(ctx context.Context, w http.ResponseWriter, responsesReq *OpenAIResponsesRequest, typedCurrent TypedRequest, stateCtx *openAIResponsesStateContext, provider, originalModel string, typedForWriter TypedRequest, stream func(*responsesStreamWriter) (*OpenAIResponsesResponse, []core.Block, error)) {
	writer, ok := s.newConfiguredResponsesStreamWriter(ctx, w, stateCtx, originalModel, typedForWriter)
	if !ok {
		return
	}
	resp, blocks, err := stream(writer)
	if err != nil {
		if !writer.started {
			s.sendProviderErrorAsOpenAI(ctx, w, provider, err)
			return
		}
		s.failAndCommitOpenAIResponsesStream(ctx, stateCtx, responsesReq, typedCurrent, writer, err, originalModel)
		return
	}
	if err := s.commitOpenAIResponsesStateWithBlocks(context.WithoutCancel(ctx), stateCtx, responsesReq, typedCurrent, resp, originalModel, blocks); err != nil {
		logger.From(ctx).Errorf("Failed to save OpenAI responses stream state: %v", err)
	}
}

func (s *Server) newConfiguredResponsesStreamWriter(ctx context.Context, rw http.ResponseWriter, stateCtx *openAIResponsesStateContext, originalModel string, typed TypedRequest) (*responsesStreamWriter, bool) {
	writer, err := newResponsesStreamWriter(rw, ctx, originalModel)
	if err != nil {
		logger.From(ctx).Errorf("Failed to initialize OpenAI responses stream: %v", err)
		s.sendOpenAIError(rw, ErrTypeServer, "Failed to initialize streaming", "stream_init_error", http.StatusInternalServerError)
		return nil, false
	}
	if stateCtx != nil && stateCtx.Conversation != nil {
		writer.SetConversationID(stateCtx.Conversation.ID)
	}
	writer.SetToolNameRegistry(responseToolNameRegistryFromCoreTools(typed.Tools))
	return writer, true
}

func (s *Server) failAndCommitOpenAIResponsesStream(ctx context.Context, stateCtx *openAIResponsesStateContext, responsesReq *OpenAIResponsesRequest, typedCurrent TypedRequest, writer *responsesStreamWriter, streamErr error, originalModel string) {
	if streamErr != nil {
		logger.From(ctx).Warnf("OpenAI responses stream failed after start: %v", streamErr)
	}
	resp, failErr := writer.Fail(streamErr)
	if failErr != nil {
		logger.From(ctx).Errorf("Failed to send OpenAI responses stream failure event: %v", failErr)
	}
	if resp == nil {
		return
	}
	if err := s.commitOpenAIResponsesStateWithBlocks(context.WithoutCancel(ctx), stateCtx, responsesReq, typedCurrent, resp, originalModel, writer.Blocks()); err != nil {
		logger.From(ctx).Errorf("Failed to save failed OpenAI responses stream state: %v", err)
	}
}
