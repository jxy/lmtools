package proxy

import (
	"lmtools/internal/logger"
	"net/http"
	"strings"
)

// A restricted key has no access to provider or local session management.
func clientPathAllowed(api, path string) bool {
	switch path {
	case "/api/v1/models/", "/v1/models":
		return true
	case "/v1/messages", "/v1/messages/count_tokens":
		return api == "messages"
	case "/v1/responses":
		return api == "responses"
	}
	return false
}

// ServeHTTP implements http.Handler
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	log := logger.From(ctx)

	if s.config != nil && s.config.ClientAPI != "" && !clientPathAllowed(s.config.ClientAPI, r.URL.Path) {
		http.Error(w, "endpoint not available to this client", http.StatusForbidden)
		return
	}

	if r.URL.Path == "/v1/conversations" || strings.HasPrefix(r.URL.Path, "/v1/conversations/") {
		s.handleOpenAIConversations(w, r)
		return
	}

	switch r.URL.Path {
	case "/":
		log.Infof("%s %s | Root endpoint accessed", r.Method, r.URL.Path)
		s.handleRoot(w, r)
	case "/api/hello":
		log.Infof("%s %s | Liveness endpoint accessed", r.Method, r.URL.Path)
		s.handleHello(w, r)
	case "/v1/messages":
		s.handleMessages(w, r)
	case "/v1/messages/count_tokens":
		s.handleCountTokens(w, r)
	case "/v1/chat/completions":
		s.handleOpenAIChatCompletions(w, r)
	case "/v1/responses":
		s.handleOpenAIResponses(w, r)
	case "/v1/responses/input_tokens":
		s.handleOpenAIResponsesInputTokens(w, r)
	case "/v1/responses/compact":
		s.handleOpenAIResponsesCompact(w, r)
	case "/v1/models", "/api/v1/models/":
		s.handleModels(w, r)
	default:
		if strings.HasPrefix(r.URL.Path, "/v1/responses/") {
			s.handleOpenAIResponsesLifecycle(w, r)
			return
		}
		log.Warnf("%s %s | Path not found", r.Method, r.URL.Path)
		http.NotFound(w, r)
	}
}

// handleRoot serves a simple health check response
func (s *Server) handleRoot(w http.ResponseWriter, r *http.Request) {
	_ = s.sendJSONResponse(r.Context(), w, map[string]string{
		"status": "ok",
		"name":   "lmtools-proxy",
	})
}

// handleHello serves the Anthropic API's unauthenticated liveness endpoint.
// Clients probing `<base-url>/api/hello` expect upstream's `{"message":"hello"}`,
// not the proxy's own `/` identity payload, and at least one of them treats a
// non-200 as a failed connectivity check.
func (s *Server) handleHello(w http.ResponseWriter, r *http.Request) {
	_ = s.sendJSONResponse(r.Context(), w, map[string]string{
		"message": "hello",
	})
}

// hasCredentials checks if the server has credentials configured for the given provider
// Returns (hasCredentials, diagnosticMessage) where diagnosticMessage explains what's missing
func (s *Server) hasCredentials(provider string) (bool, string) {
	return evaluateProviderCredentials(provider, newProviderCredentialState(s.config))
}
