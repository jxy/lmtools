package proxy

import (
	"context"
	"fmt"
	"lmtools/internal/auth"
	"lmtools/internal/constants"
	"lmtools/internal/logger"
	"lmtools/internal/modelcatalog"
	"lmtools/internal/providerconfig"
	"lmtools/internal/providerrequest"
	"lmtools/internal/providers"
	"net/http"
	"slices"
)

// handleModels handles the models listing endpoint
func (s *Server) handleModels(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	log := logger.From(ctx)

	// Log endpoint access
	log.Infof("%s %s | Models listing endpoint", r.Method, r.URL.Path)

	if r.Method != http.MethodGet {
		s.sendOpenAIError(w, ErrTypeInvalidRequest, "Method not allowed", "method_not_allowed", http.StatusMethodNotAllowed)
		return
	}

	models, err := s.fetchProviderModels(ctx)
	if err != nil {
		s.sendProviderErrorAsOpenAI(ctx, w, s.config.Provider, err)
		return
	}

	response := struct {
		Object string      `json:"object"`
		Data   []ModelItem `json:"data"`
	}{
		Object: "list",
		Data:   models,
	}

	log.Debugf("Models response: returning %d models", len(response.Data))

	// Send response using centralized helper (logs errors internally)
	_ = s.sendJSONResponse(ctx, w, response)
}

// ModelItem represents a model in the response
type ModelItem struct {
	ID                         string                 `json:"id"`
	Object                     string                 `json:"object"`
	Created                    int64                  `json:"created"`
	OwnedBy                    string                 `json:"owned_by"`
	DisplayName                string                 `json:"display_name,omitempty"`
	CreatedAt                  string                 `json:"created_at,omitempty"`
	MaxInputTokens             int64                  `json:"max_input_tokens,omitempty"`
	MaxOutputTokens            int64                  `json:"max_output_tokens,omitempty"`
	SupportedGenerationMethods []string               `json:"supported_generation_methods,omitempty"`
	Capabilities               map[string]interface{} `json:"capabilities,omitempty"`
	Metadata                   map[string]interface{} `json:"metadata,omitempty"`
}

type modelProviderCapability struct {
	Provider    string
	ParseModels func(context.Context, []byte) ([]modelcatalog.Item, string, error)
	LimitParam  string
	CursorParam string
}

func modelProviderCapabilityFor(provider string) (modelProviderCapability, bool) {
	c := modelProviderCapability{Provider: constants.NormalizeProvider(provider)}
	switch c.Provider {
	case constants.ProviderOpenAI:
		c.ParseModels = parseOpenAIModels
	case constants.ProviderAnthropic:
		c.ParseModels = parseAnthropicModels
		c.LimitParam, c.CursorParam = "limit", "after_id"
	case constants.ProviderGoogle:
		c.ParseModels = parseGoogleModels
		c.LimitParam, c.CursorParam = "pageSize", "pageToken"
	case constants.ProviderArgo:
		c.ParseModels = parseArgoModels
	default:
		return modelProviderCapability{}, false
	}
	return c, true
}

func (s *Server) fetchProviderModels(ctx context.Context) ([]ModelItem, error) {
	capability, ok := modelProviderCapabilityFor(s.config.Provider)
	if !ok {
		return nil, fmt.Errorf("unknown provider: %s", s.config.Provider)
	}

	var providerKey *auth.ProviderKey
	if apiKey := s.providerKeys().KeyForProvider(s.config.Provider); apiKey != "" {
		key, err := auth.NewProviderKey(s.config.Provider, apiKey)
		if err != nil {
			return nil, err
		}
		providerKey = &key
	}
	req, err := providerrequest.BuildModelsRequest(providerrequest.ModelsRequestOptions{
		ProviderOptions: providerconfig.Options{
			Provider:        s.config.Provider,
			ProviderURL:     s.config.ProviderURL,
			ArgoEnv:         s.config.ArgoEnv,
			ArgoLegacy:      s.config.ArgoLegacy,
			AnthropicBearer: s.config.AnthropicBearer,
			ModelsURL:       s.config.ModelsURL,
		},
		ProviderKey: providerKey,
	})
	if err != nil {
		return nil, err
	}
	logger.From(ctx).Debugf("Fetching %s models from: %s", providers.DisplayName(capability.Provider), sanitizeURLForLogging(req.URL.String()))

	return s.fetchModelPages(ctx, capability, req)
}

func (s *Server) fetchModelPage(ctx context.Context, req *http.Request) ([]byte, error) {
	resp, err := s.client.Do(ctx, req, s.config.Provider)
	if err != nil {
		return nil, fmt.Errorf("fetch models: %w", err)
	}
	defer resp.Body.Close()

	data, err := s.readResponseBody(resp)
	if err != nil {
		return nil, fmt.Errorf("read response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		logErrorResponse(ctx, providers.DisplayName(s.config.Provider), resp.StatusCode, data)
		return nil, NewResponseError(resp.StatusCode, string(data))
	}
	return data, nil
}

const maxModelListPages = 100

// Each page starts from the original URL and headers. Only providers with
// a known pagination protocol get additional query parameters.
func (s *Server) fetchModelPages(ctx context.Context, capability modelProviderCapability, req *http.Request) ([]ModelItem, error) {
	all := []ModelItem{} // An empty catalog serializes as "data": [].
	var cursor string
	seen := make(map[string]bool)
	for page := 0; page < maxModelListPages; page++ {
		pageReq := req.Clone(ctx)
		if capability.CursorParam != "" {
			query := pageReq.URL.Query()
			query.Set(capability.LimitParam, "1000")
			if cursor == "" {
				query.Del(capability.CursorParam)
			} else {
				query.Set(capability.CursorParam, cursor)
			}
			pageReq.URL.RawQuery = query.Encode()
		}

		data, err := s.fetchModelPage(ctx, pageReq)
		if err != nil {
			return nil, err
		}

		items, next, err := capability.ParseModels(ctx, data)
		if err != nil {
			return nil, err
		}
		all = slices.Grow(all, len(items))
		for _, item := range items {
			all = append(all, ModelItem(item))
		}
		if next == "" {
			return all, nil
		}
		if seen[next] {
			return nil, fmt.Errorf("%s models pagination repeated cursor %q", capability.Provider, next)
		}
		seen[next] = true
		cursor = next
	}
	return nil, fmt.Errorf("%s models pagination exceeded %d pages", capability.Provider, maxModelListPages)
}
