package proxy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"lmtools/internal/auth"
	"lmtools/internal/constants"
	"lmtools/internal/core"
	"lmtools/internal/logger"
	"lmtools/internal/providers"
	"net/http"
	"strings"
	"time"
)

func (s *Server) sendProviderStreamingJSONRequest(ctx context.Context, request providerJSONRequest) (*http.Response, error) {
	resp, _, err := s.sendProviderJSONRequest(ctx, request)
	return resp, err
}

func (s *Server) ensureStreamingResponseOK(ctx context.Context, provider string, resp *http.Response) error {
	if resp.StatusCode != http.StatusOK {
		return s.HandleStreamingError(ctx, provider, resp)
	}
	return nil
}

func consumeSSEStream(reader io.Reader, onData func(event string, data json.RawMessage) error) error {
	scanner := NewSSEScanner(reader)
	var currentEvent string
	var dataLines []string
	var recordHasEvent bool
	var recordHasComment bool

	flush := func() error {
		defer func() {
			recordHasEvent = false
			recordHasComment = false
		}()
		if len(dataLines) == 0 {
			if recordHasEvent && !recordHasComment {
				currentEvent = ""
			}
			return nil
		}
		data := strings.Join(dataLines, "\n")
		dataLines = dataLines[:0]
		event := currentEvent
		currentEvent = ""
		return onData(event, json.RawMessage(data))
	}

	for scanner.Scan() {
		line := scanner.Text()

		switch {
		case line == "":
			if err := flush(); err != nil {
				return err
			}
		case strings.HasPrefix(line, ":"):
			recordHasComment = true
		case true:
			if event, ok := sseFieldValue(line, "event"); ok {
				currentEvent = event
				recordHasEvent = true
				continue
			}
			if data, ok := sseFieldValue(line, "data"); ok {
				dataLines = append(dataLines, data)
			}
		}
	}

	if err := scanner.Err(); err != nil {
		return err
	}
	return flush()
}

// googleStreamingRequest builds and sends an HTTP request for Google streaming.
// Returns the response for streaming, caller is responsible for closing the body.
func (s *Server) googleStreamingRequest(ctx context.Context, anthReq *AnthropicRequest) (*http.Response, error) {
	// Convert to Google format
	googleReq, err := ConvertAnthropicToGoogle(ctx, anthReq)
	if err != nil {
		return nil, fmt.Errorf("convert to Google format: %w", err)
	}

	// Construct streaming URL with model
	url, err := providers.BuildGoogleModelURL(s.endpoints.Google, anthReq.Model, "streamGenerateContent")
	if err != nil {
		return nil, fmt.Errorf("build Google streaming URL: %w", err)
	}

	return s.sendProviderStreamingJSONRequest(ctx, providerJSONRequest{
		URL:         url,
		Provider:    constants.ProviderGoogle,
		RequestName: "Google",
		Payload:     googleReq,
		Configure: func(req *http.Request) {
			auth.SetProviderHeaders(req, constants.ProviderGoogle, s.providerKeys().GoogleAPIKey)
		},
	})
}

// anthropicStreamingRequest builds and sends an HTTP request for Anthropic streaming.
// Returns the response for streaming, caller is responsible for closing the body.
func (s *Server) anthropicStreamingRequest(ctx context.Context, anthReq *AnthropicRequest) (*http.Response, error) {
	// Enable streaming
	anthReq.Stream = true
	extraHeaders := map[string]string{
		"Accept": "text/event-stream",
	}
	if anthReq.Betas != "" {
		extraHeaders["anthropic-beta"] = anthReq.Betas
	}

	return s.sendProviderStreamingJSONRequest(ctx, providerJSONRequest{
		URL:          s.endpoints.Anthropic,
		Provider:     constants.ProviderAnthropic,
		RequestName:  "Anthropic",
		Payload:      anthReq,
		ExtraHeaders: extraHeaders,
		Configure: func(req *http.Request) {
			s.configureAnthropicRequest(req)
		},
	})
}

// openAIStreamingRequest builds and sends an HTTP request for OpenAI streaming.
// Returns the response for streaming, caller is responsible for closing the body.
func (s *Server) openAIStreamingRequest(ctx context.Context, anthReq *AnthropicRequest) (*http.Response, error) {
	// Convert to OpenAI format
	openAIReq, err := ConvertAnthropicToOpenAI(ctx, anthReq)
	if err != nil {
		return nil, fmt.Errorf("convert to OpenAI format: %w", err)
	}
	strippedStops := stripOpenAICompatibleStop(openAIReq)
	warnOpenAICompatibleStopSpecialProcessing(ctx, "OpenAI", strippedStops)
	openAIReq.Stream = true

	return s.sendProviderStreamingJSONRequest(ctx, providerJSONRequest{
		URL:         s.endpoints.OpenAI,
		Provider:    constants.ProviderOpenAI,
		RequestName: "OpenAI",
		Payload:     openAIReq,
		Configure:   s.configureOpenAIRequest,
	})
}

// streamFromOpenAI handles streaming from OpenAI API
func (s *Server) streamFromOpenAI(ctx context.Context, anthReq *AnthropicRequest, handler *AnthropicStreamHandler) error {
	resp, err := s.openAIStreamingRequest(ctx, anthReq)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if err := s.ensureStreamingResponseOK(ctx, constants.ProviderOpenAI, resp); err != nil {
		return err
	}
	stopHeartbeat := s.startAnthropicIdleHeartbeat(ctx, handler)
	defer stopHeartbeat()

	if err := handler.SendMessageStart(); err != nil {
		return err
	}

	// Parse OpenAI SSE stream
	parser := NewOpenAIStreamParserWithStops(handler, anthReq.StopSequences)
	return parser.Parse(resp.Body)
}

// streamFromGoogle handles streaming from Google Gemini API
func (s *Server) streamFromGoogle(ctx context.Context, anthReq *AnthropicRequest, handler *AnthropicStreamHandler) error {
	resp, err := s.googleStreamingRequest(ctx, anthReq)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if err := s.ensureStreamingResponseOK(ctx, constants.ProviderGoogle, resp); err != nil {
		return err
	}
	stopHeartbeat := s.startAnthropicIdleHeartbeat(ctx, handler)
	defer stopHeartbeat()

	if err := handler.SendMessageStart(); err != nil {
		return err
	}

	// Parse Google stream
	parser := NewGoogleStreamParser(handler)
	return parser.Parse(resp.Body)
}

// streamFromArgo handles streaming from Argo API
func (s *Server) streamFromArgo(ctx context.Context, anthReq *AnthropicRequest, handler *AnthropicStreamHandler) error {
	if s.useLegacyArgo() {
		return s.streamLegacyArgo(ctx, anthReq, handler)
	}

	switch providers.DetermineArgoModelProvider(anthReq.Model) {
	case constants.ProviderAnthropic:
		return s.streamNativeArgoAnthropic(ctx, anthReq, handler)
	default:
		return s.streamNativeArgoOpenAI(ctx, anthReq, handler)
	}
}

func (s *Server) streamLegacyArgo(ctx context.Context, anthReq *AnthropicRequest, handler *AnthropicStreamHandler) error {
	if len(anthReq.Tools) > 0 {
		pingInterval := s.config.PingInterval
		if pingInterval <= 0 {
			pingInterval = constants.DefaultPingInterval * time.Second
		}
		return s.simulateStreamingFromArgoWithInterval(ctx, anthReq, handler, pingInterval)
	}

	body, err := s.forwardToArgoStream(ctx, anthReq)
	if err != nil {
		return err
	}
	defer body.Close()

	if err := handler.SendMessageStart(); err != nil {
		return err
	}

	parser := NewArgoStreamParser(handler)
	if s.config.PingInterval > 0 {
		return parser.ParseWithPingInterval(body, s.validatePingInterval(ctx, s.config.PingInterval))
	}
	return parser.Parse(body)
}

func (s *Server) streamNativeArgoAnthropic(ctx context.Context, anthReq *AnthropicRequest, handler *AnthropicStreamHandler) error {
	resp, err := s.argoAnthropicStreamingRequest(ctx, anthReq)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if err := s.ensureStreamingResponseOK(ctx, constants.ProviderArgo, resp); err != nil {
		return err
	}
	stopHeartbeat := s.startAnthropicIdleHeartbeat(ctx, handler)
	defer stopHeartbeat()

	return s.parseAnthropicStream(resp.Body, handler)
}

func (s *Server) streamNativeArgoOpenAI(ctx context.Context, anthReq *AnthropicRequest, handler *AnthropicStreamHandler) error {
	resp, err := s.argoOpenAIStreamingRequestFromAnthropic(ctx, anthReq)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if err := s.ensureStreamingResponseOK(ctx, constants.ProviderArgo, resp); err != nil {
		return err
	}
	stopHeartbeat := s.startAnthropicIdleHeartbeat(ctx, handler)
	defer stopHeartbeat()

	if err := handler.SendMessageStart(); err != nil {
		return err
	}

	parser := NewOpenAIStreamParserWithStops(handler, anthReq.StopSequences)
	return parser.Parse(resp.Body)
}

// streamFromAnthropic handles streaming from Anthropic API
func (s *Server) streamFromAnthropic(ctx context.Context, anthReq *AnthropicRequest, handler *AnthropicStreamHandler) error {
	resp, err := s.anthropicStreamingRequest(ctx, anthReq)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if err := s.ensureStreamingResponseOK(ctx, constants.ProviderAnthropic, resp); err != nil {
		return err
	}
	stopHeartbeat := s.startAnthropicIdleHeartbeat(ctx, handler)
	defer stopHeartbeat()

	// Parse Anthropic SSE stream directly
	return s.parseAnthropicStream(resp.Body, handler)
}

// parseAnthropicStream parses Anthropic's SSE format
func (s *Server) parseAnthropicStream(body io.Reader, handler *AnthropicStreamHandler) error {
	log := logger.From(handler.ctx)
	if err := consumeSSEStream(body, func(currentEvent string, data json.RawMessage) error {
		// The ALCF gateway sends a refusal as a Chat Completions chunk, also on
		// its Messages route; the handler turns the error into an error event.
		if message, ok := core.ALCFGatewayRefusal(data); ok {
			return fmt.Errorf("upstream stream error: %s", message)
		}
		var envelope struct {
			Type string `json:"type"`
		}
		if err := json.Unmarshal(data, &envelope); err != nil {
			return fmt.Errorf("invalid upstream %s: %v", currentEvent, err)
		}
		if currentEvent == "" {
			currentEvent = envelope.Type
		}
		if envelope.Type != "" && currentEvent != envelope.Type {
			return fmt.Errorf("upstream Messages event name and type disagree")
		}
		recognized := warnAnthropicStreamEventFields(handler.ctx, currentEvent, data, true)
		switch currentEvent {
		case EventMessageStart:
			var evt MessageStartEvent
			if err := json.Unmarshal(data, &evt); err != nil {
				return fmt.Errorf("invalid upstream %s: %v", currentEvent, err)
			}
			handler.UpdateModel(evt.Message.Model)
			if evt.Message.Usage != nil {
				handler.SetUsage(evt.Message.Usage.InputTokens, evt.Message.Usage.OutputTokens)
			}
			// evt gives the model and the counts the handler keeps; the client
			// gets the event as the provider sent it. Encoding evt would drop a
			// cache count the provider reported as 0, and every field evt has no
			// place for.
			return handler.SendEvent(EventMessageStart, data)

		case EventContentBlockStart:
			var evt ContentBlockStartEvent
			if err := json.Unmarshal(data, &evt); err != nil {
				return fmt.Errorf("invalid upstream %s: %v", currentEvent, err)
			}
			log.Debugf("Content block start: type=%s", evt.ContentBlock.Type)
			return handler.SendEvent(EventContentBlockStart, data)

		case EventContentBlockDelta:
			var evt ContentBlockDeltaEvent
			if err := json.Unmarshal(data, &evt); err != nil {
				return fmt.Errorf("invalid upstream %s: %v", currentEvent, err)
			}
			if evt.Delta.Type == "input_json_delta" {
				if evt.Delta.PartialJSON == nil {
					return fmt.Errorf("invalid upstream input_json_delta: missing partial_json string")
				}
				return handler.SendEvent(EventContentBlockDelta, data)
			}
			if evt.Delta.Type == "text_delta" {
				handler.state.AccumulatedText += evt.Delta.Text
			}
			return handler.SendEvent(EventContentBlockDelta, data)

		case EventContentBlockStop:
			var evt ContentBlockStopEvent
			if err := json.Unmarshal(data, &evt); err != nil {
				return fmt.Errorf("invalid upstream %s: %v", currentEvent, err)
			}
			return handler.SendEvent(EventContentBlockStop, data)

		case EventMessageDelta:
			// Partial updates must preserve every count the provider omitted.
			var reported struct {
				Delta MessageDelta `json:"delta"`
				Usage *struct {
					InputTokens  *int `json:"input_tokens"`
					OutputTokens *int `json:"output_tokens"`
				} `json:"usage"`
			}
			if err := json.Unmarshal(data, &reported); err != nil {
				return fmt.Errorf("invalid upstream %s: %v", currentEvent, err)
			}
			if reported.Usage != nil {
				handler.SetParsedUsage(reported.Usage.InputTokens, reported.Usage.OutputTokens)
			}
			return handler.SendEvent(EventMessageDelta, data)

		case EventMessageStop:
			var evt MessageStopEvent
			if err := json.Unmarshal(data, &evt); err != nil {
				return fmt.Errorf("invalid upstream %s: %v", currentEvent, err)
			}
			if err := handler.SendEvent(EventMessageStop, data); err != nil {
				return err
			}
			return errStopConsumingSSERecords

		case EventPing:
			var evt PingEvent
			if err := json.Unmarshal(data, &evt); err != nil {
				return fmt.Errorf("invalid upstream %s: %v", currentEvent, err)
			}
			return handler.SendEvent(EventPing, evt)

		case EventError:
			var evt ErrorEvent
			if err := json.Unmarshal(data, &evt); err != nil {
				return fmt.Errorf("invalid upstream %s: %v", currentEvent, err)
			}
			if err := handler.SendEvent(EventError, evt); err != nil {
				return err
			}
			log.Errorf("Anthropic upstream stream error: %s: %s", evt.Error.Type, evt.Error.Message)
			return errStopConsumingSSERecords

		default:
			if !recognized {
				log.Warnf("Unknown Anthropic SSE event type %q ignored: %s", currentEvent, string(data))
			}
			return nil
		}
	}); err != nil {
		if errors.Is(err, errStopConsumingSSERecords) {
			return nil
		}
		return err
	}

	return nil
}

// warnAnthropicStreamEventFields warns about the fields of an Anthropic stream
// event that its typed value has no place for, and reports whether it knows the
// event type. Native Messages clients receive the provider's message and
// content events. The converters use only the fields they understand.
func warnAnthropicStreamEventFields(ctx context.Context, currentEvent string, data json.RawMessage, relayed bool) bool {
	disposition := "ignored"
	if relayed {
		disposition = "forwarded to the client"
	}
	switch currentEvent {
	case EventMessageStart:
		warnUnknownFieldsWithDisposition(ctx, data, MessageStartEvent{}, "Anthropic stream message_start", disposition)
		return true
	case EventContentBlockStart:
		warnUnknownFieldsWithDisposition(ctx, data, ContentBlockStartEvent{}, "Anthropic stream content_block_start", disposition)
		return true
	case EventContentBlockDelta:
		warnUnknownFieldsWithDisposition(ctx, data, ContentBlockDeltaEvent{}, "Anthropic stream content_block_delta", disposition)
		return true
	case EventContentBlockStop:
		warnUnknownFieldsWithDisposition(ctx, data, ContentBlockStopEvent{}, "Anthropic stream content_block_stop", disposition)
		return true
	case EventMessageDelta:
		warnUnknownFieldsWithDisposition(ctx, data, MessageDeltaEvent{}, "Anthropic stream message_delta", disposition)
		return true
	case EventMessageStop:
		warnUnknownFieldsWithDisposition(ctx, data, MessageStopEvent{}, "Anthropic stream message_stop", disposition)
		return true
	case EventError:
		warnUnknownFields(ctx, data, ErrorEvent{}, "Anthropic stream error")
		return true
	case EventPing:
		warnUnknownFields(ctx, data, PingEvent{}, "Anthropic stream ping")
		return true
	default:
		return false
	}
}

// validatePingInterval ensures the ping interval is within acceptable bounds
func (s *Server) validatePingInterval(ctx context.Context, pingInterval time.Duration) time.Duration {
	log := logger.From(ctx)

	if pingInterval < minPingInterval {
		log.Warnf("Ping interval %v is below minimum %v, using minimum", pingInterval, minPingInterval)
		return minPingInterval
	}

	if pingInterval > maxPingInterval {
		log.Warnf("Ping interval %v exceeds maximum %v, using maximum", pingInterval, maxPingInterval)
		return maxPingInterval
	}

	return pingInterval
}

func (s *Server) startAnthropicIdleHeartbeat(ctx context.Context, handler *AnthropicStreamHandler) func() {
	pingInterval := constants.DefaultPingInterval * time.Second
	if s.config.PingInterval > 0 {
		pingInterval = s.validatePingInterval(ctx, s.config.PingInterval)
	}
	return handler.StartIdleHeartbeat(pingInterval)
}

// waitForArgoResponseWithPings waits for Argo response while sending pings
func (s *Server) waitForArgoResponseWithPings(ctx context.Context, anthReq *AnthropicRequest, handler *AnthropicStreamHandler, pingInterval time.Duration) (*ArgoChatResponse, error) {
	log := logger.From(ctx)

	// Create response channel
	type result struct {
		resp *ArgoChatResponse
		err  error
	}
	respChan := make(chan result, 1)

	// Start request in background
	go func() {
		resp, err := s.forwardToArgo(ctx, anthReq)
		respChan <- result{resp, err}
	}()

	nextPingAt := time.Now().Add(pingInterval)
	timer := time.NewTimer(pingInterval)
	defer timer.Stop()

	// Send pings until response arrives
	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()

		case res := <-respChan:
			now := time.Now()
			for !nextPingAt.After(now) {
				if err := handler.SendPing(); err != nil {
					log.Warnf("Failed to send ping: %v", err)
					break
				}
				nextPingAt = nextPingAt.Add(pingInterval)
			}
			return res.resp, res.err

		case <-timer.C:
			if err := handler.SendPing(); err != nil {
				log.Warnf("Failed to send ping: %v", err)
			}
			nextPingAt = nextPingAt.Add(pingInterval)
			wait := time.Until(nextPingAt)
			if wait < 0 {
				wait = 0
			}
			timer.Reset(wait)
		}
	}
}

// simulateStreamingFromArgoWithInterval simulates streaming with a specific interval
func (s *Server) simulateStreamingFromArgoWithInterval(ctx context.Context, anthReq *AnthropicRequest, handler *AnthropicStreamHandler, pingInterval time.Duration) error {
	log := logger.From(ctx)

	// Send message_start up front so clients receive it before any pings
	if err := handler.SendMessageStart(); err != nil {
		return err
	}

	// If ping interval specified, wait with pings
	var argoResp *ArgoChatResponse
	var err error

	if pingInterval > 0 {
		log.Debugf("Waiting for Argo response with pings every %v", pingInterval)
		argoResp, err = s.waitForArgoResponseWithPings(ctx, anthReq, handler, pingInterval)
	} else {
		// Get non-streaming response from Argo
		argoResp, err = s.forwardToArgo(ctx, anthReq)
	}

	if err != nil {
		return err
	}

	// Convert to Anthropic format
	anthResp := ConvertLegacyArgoToAnthropicWithRequest(argoResp, anthReq.Model, anthReq)

	// Update model in handler
	handler.UpdateModel(anthResp.Model)

	// Stream the content
	if err := streamSimulatedContentBlocks(ctx, anthResp.Content, anthropicSimulatedContentEmitter{
		ctx:     ctx,
		handler: handler,
	}); err != nil {
		return err
	}

	// Use the new FinishStream helper for consistent completion
	return handler.FinishStream(anthResp.StopReason, anthResp.Usage)
}

// streamOpenAIFromAnthropic handles streaming from Anthropic API and converts to OpenAI format
func (s *Server) streamOpenAIFromAnthropic(ctx context.Context, anthReq *AnthropicRequest, writer *OpenAIStreamWriter) error {
	resp, err := s.anthropicStreamingRequest(ctx, anthReq)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if err := s.ensureStreamingResponseOK(ctx, constants.ProviderAnthropic, resp); err != nil {
		return err
	}

	return s.convertAnthropicStreamToOpenAI(ctx, resp.Body, writer)
}

// convertAnthropicStreamToOpenAI converts an Anthropic SSE stream to OpenAI format.
// This function handles the SSE parsing and format conversion, keeping HTTP concerns
// in the caller (streamOpenAIFromAnthropic).
func (s *Server) convertAnthropicStreamToOpenAI(ctx context.Context, body io.Reader, writer *OpenAIStreamWriter) error {
	// Create converter
	converter := NewOpenAIStreamConverter(writer, ctx)

	if err := consumeSSEStream(body, func(currentEvent string, data json.RawMessage) error {
		if !warnAnthropicStreamEventFields(ctx, currentEvent, data, false) {
			logger.From(ctx).Warnf("Unknown Anthropic SSE event type %q ignored during OpenAI conversion: %s", currentEvent, string(data))
		}
		if err := converter.HandleAnthropicEvent(currentEvent, data); err != nil {
			return handleStreamError(ctx, writer, "AnthropicToOpenAIConverter", err)
		}
		return nil
	}); err != nil {
		if handleErr := handleStreamError(ctx, nil, "AnthropicToOpenAISSEScanner", err); handleErr != nil {
			return handleErr
		}
	}

	return nil
}

// streamOpenAIFromGoogle handles streaming from Google AI API and converts to OpenAI format
func (s *Server) streamOpenAIFromGoogle(ctx context.Context, anthReq *AnthropicRequest, writer *OpenAIStreamWriter) error {
	resp, err := s.googleStreamingRequest(ctx, anthReq)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if err := s.ensureStreamingResponseOK(ctx, constants.ProviderGoogle, resp); err != nil {
		return err
	}

	return s.convertGoogleStreamToOpenAI(ctx, resp.Body, writer)
}

// convertGoogleStreamToOpenAI converts a Google SSE stream to OpenAI format.
// This function handles the SSE parsing and format conversion, keeping HTTP concerns
// in the caller (streamOpenAIFromGoogle).
func (s *Server) convertGoogleStreamToOpenAI(ctx context.Context, body io.Reader, writer *OpenAIStreamWriter) error {
	// Create converter
	converter := NewOpenAIStreamConverter(writer, ctx)

	if err := consumeSSEStream(body, func(_ string, data json.RawMessage) error {
		warnUnknownFields(ctx, data, GoogleResponse{}, "Google stream chunk")
		chunk, err := core.ParseGoogleStreamChunk(data)
		if err != nil {
			return err
		}
		if err := converter.HandleGoogleChunk(chunk); err != nil {
			return handleStreamError(ctx, writer, "GoogleToOpenAIConverter", err)
		}
		return nil
	}); err != nil {
		return err
	}

	return nil
}

// streamOpenAIFromArgo handles streaming from Argo API and converts to OpenAI format
func (s *Server) streamOpenAIFromArgo(ctx context.Context, anthReq *AnthropicRequest, writer *OpenAIStreamWriter) error {
	if s.useLegacyArgo() {
		if len(anthReq.Tools) > 0 {
			return s.simulateOpenAIStreamFromArgo(ctx, anthReq, writer)
		}

		body, err := s.forwardToArgoStream(ctx, anthReq)
		if err != nil {
			return err
		}
		defer body.Close()

		converter := NewOpenAIStreamConverter(writer, ctx)
		buffer := make([]byte, 1024)
		for {
			n, readErr := body.Read(buffer)
			if n > 0 {
				if err := converter.HandleArgoText(string(buffer[:n])); err != nil {
					return err
				}
			}
			if readErr == io.EOF {
				return converter.FinishStream("stop", nil)
			}
			if readErr != nil {
				return readErr
			}
		}
	}

	switch providers.DetermineArgoModelProvider(anthReq.Model) {
	case constants.ProviderAnthropic:
		resp, err := s.argoAnthropicStreamingRequest(ctx, anthReq)
		if err != nil {
			return err
		}
		defer resp.Body.Close()

		if err := s.ensureStreamingResponseOK(ctx, constants.ProviderArgo, resp); err != nil {
			return err
		}

		return s.convertAnthropicStreamToOpenAI(ctx, resp.Body, writer)
	default:
		return fmt.Errorf("direct Argo OpenAI streaming should bypass conversion path")
	}
}

// simulateOpenAIStreamFromArgo simulates OpenAI streaming when Argo has tools
func (s *Server) simulateOpenAIStreamFromArgo(ctx context.Context, anthReq *AnthropicRequest, writer *OpenAIStreamWriter) error {
	// Get non-streaming response from Argo
	argoResp, err := s.forwardToArgo(ctx, anthReq)
	if err != nil {
		return err
	}

	// Convert to Anthropic format
	anthResp := ConvertLegacyArgoToAnthropicWithRequest(argoResp, anthReq.Model, anthReq)

	// Log tool calls from response if present
	logToolUseBlocks(ctx, anthResp.Content, false)

	if err := streamSimulatedContentBlocks(ctx, anthResp.Content, &openAISimulatedContentEmitter{
		writer: writer,
	}); err != nil {
		return err
	}

	// Usage Streaming Implementation:
	//
	// OpenAI format requires special handling for usage information:
	// 1. Check if constants.IncludeUsageKey is true (via Anthropic metadata)
	// 2. If false (default): No usage chunk is sent
	// 3. If true: Send usage as a separate chunk after finish_reason
	//
	// The metadata key constants.IncludeUsageKey is used to pass this
	// OpenAI-specific option through the Anthropic request format.
	//
	// Note: Intermediate chunks have explicit "usage: null" due to the
	// OpenAIStreamChunk.Usage field being a pointer without omitempty tag.
	// This matches OpenAI's behavior where usage is always present in the schema.
	// The include_usage flag is now set when creating the writer in handlers_openai.go

	// Map stop reason to finish reason
	finishReason := MapStopReasonToOpenAIFinishReason(anthResp.StopReason)

	// Write finish sequence: final chunk with finish_reason, optional usage, then [DONE]
	return writer.WriteFinish(finishReason, AnthropicUsageToOpenAI(anthResp.Usage))
}
