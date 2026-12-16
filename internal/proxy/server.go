package proxy

import (
	"context"
	"fmt"
	"lmtools/internal/logger"
	"lmtools/internal/retry"
	"net/http"
	"sync"
	"time"
)

// retryLoggerAdapter adapts the context-aware logger to retry.Logger interface
type retryLoggerAdapter struct {
	ctx context.Context
}

func (r *retryLoggerAdapter) Infof(format string, args ...interface{}) {
	if r.ctx != nil {
		logger.From(r.ctx).Infof(format, args...)
	} else {
		// Fallback when no request context is available
		logger.GetLogger().Infof(format, args...)
	}
}

func (r *retryLoggerAdapter) Debugf(format string, args ...interface{}) {
	if r.ctx != nil {
		logger.From(r.ctx).Debugf(format, args...)
	} else {
		// Fallback when no request context is available
		logger.GetLogger().Debugf(format, args...)
	}
}

func (r *retryLoggerAdapter) Errorf(format string, args ...interface{}) {
	if r.ctx != nil {
		logger.From(r.ctx).Errorf(format, args...)
	} else {
		// Fallback when no request context is available
		logger.GetLogger().Errorf(format, args...)
	}
}

const (
	// minPingInterval is the minimum allowed ping interval to prevent CPU spinning
	minPingInterval = 100 * time.Millisecond
	// maxPingInterval is the maximum allowed ping interval to prevent timeouts
	maxPingInterval = 60 * time.Second
	// noProviderRequestTimeout disables http.Client's total request deadline.
	// Provider requests still end on context cancellation, transport errors, or
	// provider-side connection close. This avoids cutting off long streams.
	noProviderRequestTimeout time.Duration = 0
)

// Server represents the API proxy server.
// It stores both config (for credentials, provider name, and settings) and
// endpoints (for precomputed URLs). All URL access should use s.endpoints.*,
// while credentials and configuration use s.config.*. Endpoints are always
// derived from Config via NewEndpoints() in NewServer.
type Server struct {
	config         *Config
	endpoints      *Endpoints
	mapper         *ModelMapper
	client         *retry.Client
	responsesState *responsesState
	// responsesModelAliases maps OpenAI response IDs to client-visible model aliases.
	// It is process-local and intentionally not persisted.
	responsesModelAliasMu sync.RWMutex
	responsesModelAliases map[string]string
	backgroundMu          sync.Mutex
	backgroundCancel      map[string]context.CancelFunc
}

// NewServer creates a new API proxy server.
// It initializes endpoints and returns an error if initialization fails.
func NewServer(config *Config) (http.Handler, error) {
	// Create endpoints - single source of truth for URL initialization
	endpoints, err := NewEndpoints(config)
	if err != nil {
		return nil, fmt.Errorf("initialize endpoints: %w", err)
	}

	mapper := NewModelMapper(config)
	server := &Server{
		config:                config,
		endpoints:             endpoints,
		mapper:                mapper,
		client:                retry.NewClientWithProviderDefaults(noProviderRequestTimeout, &retryLoggerAdapter{ctx: context.Background()}, extractRequestLogger),
		responsesState:        newResponsesState(config.SessionsDir),
		responsesModelAliases: make(map[string]string),
		backgroundCancel:      make(map[string]context.CancelFunc),
	}

	if config.RequireSSHForward {
		transport, ok := server.client.GetHTTPClient().Transport.(*http.Transport)
		if !ok {
			return nil, fmt.Errorf("cannot verify SSH connections on this transport")
		}
		transport.DialContext = dialSSHForward
	}

	// Wrap with consolidated middleware
	handler := http.Handler(server)
	handler = NewProxyMiddleware(handler, config)

	return handler, nil
}
