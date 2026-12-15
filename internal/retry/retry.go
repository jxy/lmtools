package retry

import (
	"bytes"
	"context"
	stdErrors "errors"
	"fmt"
	"io"
	"lmtools/internal/constants"
	"lmtools/internal/errors"
	"math"
	"math/rand"
	"net"
	"net/http"
	"strconv"
	"sync"
	"syscall"
	"time"
)

// Config defines retry behavior
type Config struct {
	MaxRetries     int
	InitialBackoff time.Duration
	MaxBackoff     time.Duration
	BackoffFactor  float64
	// LoggerFromContext is an optional function to extract a logger from context
	// If set, the retryer will try to get a logger from this function
	LoggerFromContext func(context.Context) Logger
}

// DefaultMaxRetries is how many more times a failed request is sent when
// the caller names no count: eleven attempts in all. lmc's -retries
// defaults to it.
const DefaultMaxRetries = 10

// maxBackoff caps the wait before every attempt, whatever the provider.
const maxBackoff = 60 * time.Second

// DefaultConfig returns default retry configuration
func DefaultConfig() *Config {
	return &Config{
		MaxRetries:     DefaultMaxRetries,
		InitialBackoff: 1 * time.Second,
		MaxBackoff:     maxBackoff,
		BackoffFactor:  2.0,
	}
}

// providerConfigs holds the providers whose retries differ from
// DefaultConfig's; every other provider, lmc's requests and tool rounds
// among them, uses DefaultConfig.
var providerConfigs = map[string]Config{
	constants.ProviderOpenAI: {
		MaxRetries:     8,
		InitialBackoff: 2 * time.Second,
		MaxBackoff:     maxBackoff,
		BackoffFactor:  2.0,
	},
	constants.ProviderGoogle: {
		MaxRetries:     8,
		InitialBackoff: 1 * time.Second,
		MaxBackoff:     maxBackoff,
		BackoffFactor:  1.5,
	},
}

// ProviderConfig returns provider-specific retry configuration
func ProviderConfig(provider string) *Config {
	if cfg, ok := providerConfigs[provider]; ok {
		return &cfg
	}
	return DefaultConfig()
}

// Retryer handles retry logic for HTTP requests
type Retryer struct {
	config *Config
	rng    *rand.Rand
	mu     sync.Mutex
	logger Logger
}

// Logger interface for retry operations
type Logger interface {
	Infof(format string, args ...interface{})
	Debugf(format string, args ...interface{})
	Errorf(format string, args ...interface{})
}

// discardLogger is a no-op logger that discards all log messages
type discardLogger struct{}

func (discardLogger) Infof(format string, args ...interface{})  {}
func (discardLogger) Debugf(format string, args ...interface{}) {}
func (discardLogger) Errorf(format string, args ...interface{}) {}

// defaultDiscardLogger is the package-level discard logger instance
var defaultDiscardLogger Logger = discardLogger{}

// NewRetryer creates a new retryer with the given configuration
func NewRetryer(config *Config, logger Logger) *Retryer {
	if config == nil {
		config = DefaultConfig()
	}
	if logger == nil {
		logger = defaultDiscardLogger
	}
	return &Retryer{
		config: config,
		rng:    rand.New(rand.NewSource(time.Now().UnixNano())),
		logger: logger,
	}
}

// getLogger returns the appropriate logger for the given context
// It first tries to get a logger from LoggerFromContext function,
// then falls back to the retryer's logger
func (r *Retryer) getLogger(ctx context.Context) Logger {
	if r.config.LoggerFromContext != nil {
		if logger := r.config.LoggerFromContext(ctx); logger != nil {
			return logger
		}
	}
	return r.logger
}

// Do executes an HTTP request with retry logic
func (r *Retryer) Do(ctx context.Context, client *http.Client, req *http.Request, bodyBytes []byte) (*http.Response, error) {
	if r.config.MaxRetries < 0 {
		return nil, errors.WrapError("validate retry config", stdErrors.New("max retries must be >= 0"))
	}

	var lastErr error
	var lastReason string
	var overrideBackoff time.Duration
	for attempt := 0; attempt <= r.config.MaxRetries; attempt++ {
		// A discarded response may have spent the remaining budget.
		if err := checkSend(ctx); err != nil {
			return nil, err
		}
		// Wait before retry (except first attempt)
		if attempt > 0 {
			backoff := r.calculateBackoff(attempt - 1)

			// Use Retry-After override if set
			if overrideBackoff > 0 {
				backoff = overrideBackoff
				overrideBackoff = 0 // Reset after use
			}
			reportProgress(ctx, Progress{Attempt: attempt + 1, Total: r.config.MaxRetries + 1, Delay: backoff, Reason: lastReason})

			// Try to get request logger from context first
			logger := r.getLogger(ctx)
			if logger != nil {
				logger.Infof("Retry attempt %d/%d after %v due to: %v", attempt, r.config.MaxRetries, backoff, lastErr)
			}

			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(backoff):
				// Continue to next attempt
			}
		}

		reportProgress(ctx, Progress{Attempt: attempt + 1, Total: r.config.MaxRetries + 1})
		// Clone request with fresh body
		reqClone := req.Clone(ctx)
		if len(bodyBytes) > 0 {
			reqClone.Body = io.NopCloser(bytes.NewReader(bodyBytes))
			reqClone.ContentLength = int64(len(bodyBytes))
		}

		// Send request
		resp, err := client.Do(reqClone)
		if err != nil {
			// Don't retry on context cancellation
			if stdErrors.Is(err, context.Canceled) || stdErrors.Is(err, context.DeadlineExceeded) {
				return nil, err
			}
			if isRetryableTransportError(err) {
				lastErr = errors.WrapError("execute request", fmt.Errorf("attempt %d: %s %s -> %v", attempt+1, req.Method, req.URL, err))
				lastReason = transportReason(err)
				continue
			}
			// Permanent error
			return nil, errors.WrapError("execute request", fmt.Errorf("permanent error on attempt %d: %s %s -> %v", attempt+1, req.Method, req.URL, err))
		}

		// Check if response is retryable
		if !r.shouldRetryResponse(resp) || attempt == r.config.MaxRetries {
			// Return final HTTP failures intact as well; the caller owns the body.
			return resp, nil
		}

		// Drain and close response body for connection reuse
		logDiscardedResponse(r.getLogger(ctx), resp, DrainAndClose(resp), attempt+1, r.config.MaxRetries+1)
		lastErr = errors.WrapError("HTTP request", fmt.Errorf("attempt %d: %s %s -> HTTP %d", attempt+1, req.Method, req.URL, resp.StatusCode))
		lastReason = fmt.Sprintf("HTTP %d", resp.StatusCode)

		// Parse Retry-After header if present
		if retryAfter := ExtractRetryAfter(resp); retryAfter > 0 {
			nextBackoff := r.calculateBackoff(attempt)
			// Use the maximum of Retry-After and calculated backoff
			if retryAfter > nextBackoff {
				overrideBackoff = retryAfter
				logger := r.getLogger(ctx)
				if logger != nil {
					logger.Infof("Retry-After header suggests waiting %v (vs calculated %v)", retryAfter, nextBackoff)
				}
			}
		}
	}

	return nil, errors.WrapError("retry exhausted", fmt.Errorf("all %d attempts failed for %s %s, last error: %w", r.config.MaxRetries+1, req.Method, req.URL, lastErr))
}

// DoWithFunc executes a function with retry logic
func (r *Retryer) DoWithFunc(ctx context.Context, fn func() (*http.Response, error)) (*http.Response, error) {
	if r.config.MaxRetries < 0 {
		return nil, errors.WrapError("validate retry config", stdErrors.New("max retries must be >= 0"))
	}

	// Resolve logger once for this operation
	logger := r.getLogger(ctx)

	var lastErr error
	var lastReason string
	var overrideBackoff time.Duration

	for attempt := 0; attempt <= r.config.MaxRetries; attempt++ {
		// A discarded response may have spent the remaining budget.
		if err := checkSend(ctx); err != nil {
			return nil, err
		}
		// Wait before retry (except first attempt)
		if attempt > 0 {
			backoff := r.calculateBackoff(attempt - 1)
			if overrideBackoff > 0 {
				backoff = overrideBackoff
				overrideBackoff = 0
			}
			reportProgress(ctx, Progress{Attempt: attempt + 1, Total: r.config.MaxRetries + 1, Delay: backoff, Reason: lastReason})

			// Try to get request logger from context first
			if logger != nil {
				logger.Debugf("Retry attempt %d/%d after %v due to: %v", attempt, r.config.MaxRetries, backoff, lastErr)
			}

			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(backoff):
				// Continue to next attempt
			}
		}

		// Execute the function
		reportProgress(ctx, Progress{Attempt: attempt + 1, Total: r.config.MaxRetries + 1})
		resp, err := fn()

		// Check if we should retry
		if err == nil && resp != nil {
			// Check if the response indicates we should retry
			if !r.shouldRetryResponse(resp) || attempt == r.config.MaxRetries {
				return resp, nil
			}
			logDiscardedResponse(logger, resp, DrainAndClose(resp), attempt+1, r.config.MaxRetries+1)
			// Log error response for debugging
			if resp.StatusCode >= 500 {
				if logger != nil {
					logger.Errorf("HTTP %d error response from %s", resp.StatusCode, resp.Request.URL)
				}
			}
			lastErr = errors.WrapError("HTTP response", fmt.Errorf("HTTP %d response", resp.StatusCode))
			lastReason = fmt.Sprintf("HTTP %d", resp.StatusCode)
			if retryAfter := ExtractRetryAfter(resp); retryAfter > 0 {
				nextBackoff := r.calculateBackoff(attempt)
				if retryAfter > nextBackoff {
					overrideBackoff = retryAfter
					if logger != nil {
						logger.Infof("Retry-After header suggests waiting %v (vs calculated %v)", retryAfter, nextBackoff)
					}
				}
			}
		} else {
			if err != nil {
				if stdErrors.Is(err, context.Canceled) || stdErrors.Is(err, context.DeadlineExceeded) {
					return nil, err
				}
				var streamErr *streamStartError
				if stdErrors.As(err, &streamErr) {
					// Logged like a 5xx response above, since the caller
					// never sees this stream.
					if logger != nil {
						logger.Errorf("%v", err)
					}
					lastReason = streamErr.reason
				} else if !isRetryableTransportError(err) {
					return nil, errors.WrapError("execute request", err)
				} else {
					lastReason = transportReason(err)
				}
			}
			lastErr = err
		}

		// Check if context is cancelled
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
	}

	return nil, errors.WrapError("max retries exceeded", lastErr)
}

// transportReason names a retried connection failure in a few words.
func transportReason(err error) string {
	var netErr net.Error
	if stdErrors.As(err, &netErr) && netErr.Timeout() {
		return "a timeout"
	}
	return "a connection error"
}

func isRetryableTransportError(err error) bool {
	if err == nil || stdErrors.Is(err, context.Canceled) || stdErrors.Is(err, context.DeadlineExceeded) {
		return false
	}
	var netErr net.Error
	if stdErrors.As(err, &netErr) {
		if netErr.Timeout() {
			return true
		}
		type temporary interface{ Temporary() bool }
		if temp, ok := netErr.(temporary); ok && temp.Temporary() {
			return true
		}
	}
	if stdErrors.Is(err, io.ErrUnexpectedEOF) || stdErrors.Is(err, io.EOF) {
		return true
	}
	for _, code := range []syscall.Errno{syscall.ECONNRESET, syscall.ECONNREFUSED, syscall.EPIPE} {
		if stdErrors.Is(err, code) {
			return true
		}
	}
	return false
}

// shouldRetryResponse determines if a response warrants a retry
func (r *Retryer) shouldRetryResponse(resp *http.Response) bool {
	return retryableStatus(resp.StatusCode)
}

// retryableStatus reports whether a request that failed with this HTTP
// status is worth sending again.
func retryableStatus(status int) bool {
	// Retry on specific status codes
	switch status {
	case http.StatusRequestTimeout, // 408
		http.StatusTooManyRequests,     // 429
		425,                            // Too Early
		http.StatusInternalServerError, // 500
		http.StatusBadGateway,          // 502
		http.StatusServiceUnavailable,  // 503
		http.StatusGatewayTimeout:      // 504
		return true
	default:
		// Don't retry client errors (4xx) except specific ones above
		if status >= 400 && status < 500 {
			return false
		}
		// Retry other server errors
		return status >= 500
	}
}

// calculateBackoff calculates the backoff duration for a given attempt
func (r *Retryer) calculateBackoff(attempt int) time.Duration {
	// Exponential backoff with jitter
	backoff := float64(r.config.InitialBackoff) * math.Pow(r.config.BackoffFactor, float64(attempt))

	// Add jitter (±25%) with thread-safe random
	r.mu.Lock()
	jitter := (r.rng.Float64() - 0.5) * 0.5
	r.mu.Unlock()
	backoff = backoff * (1 + jitter)

	// Cap at max backoff only if it's set (non-zero)
	if r.config.MaxBackoff > 0 && backoff > float64(r.config.MaxBackoff) {
		backoff = float64(r.config.MaxBackoff)
	}

	return time.Duration(backoff)
}

const maxRetryDrainBytes int64 = 64 * 1024

// DrainAndClose drains a bounded response body prefix to enable connection reuse without blocking retries indefinitely.
// It returns the bytes it drained, for the DEBUG log.
func DrainAndClose(resp *http.Response) []byte {
	if resp == nil || resp.Body == nil {
		return nil
	}
	drained, _ := io.ReadAll(io.LimitReader(resp.Body, maxRetryDrainBytes))
	resp.Body.Close()
	return drained
}

// logDiscardedResponse records at DEBUG a response the retry loop throws
// away for another attempt: its status line and headers, and body, what was
// read of it. The caller logs only the response Do returns, so DEBUG's wire
// log would otherwise keep nothing of the attempt but the error it was
// retried for.
func logDiscardedResponse(logger Logger, resp *http.Response, body []byte, attempt, attempts int) {
	if logger == nil {
		return
	}
	var head bytes.Buffer
	proto := resp.Proto
	if proto == "" {
		proto = "HTTP/1.1"
	}
	status := resp.Status
	if status == "" {
		status = fmt.Sprintf("%d %s", resp.StatusCode, http.StatusText(resp.StatusCode))
	}
	fmt.Fprintf(&head, "%s %s\r\n", proto, status)
	_ = resp.Header.Write(&head)
	head.WriteString("\r\n")
	logger.Debugf("WIRE BACKEND RESPONSE HEADERS (attempt %d/%d, retried):\n%s", attempt, attempts, head.Bytes())
	logger.Debugf("WIRE BACKEND RESPONSE BODY (attempt %d/%d, retried):\n%s", attempt, attempts, body)
}

// ExtractRetryAfter extracts the Retry-After header value
func ExtractRetryAfter(resp *http.Response) time.Duration {
	if resp == nil {
		return 0
	}

	retryAfter := resp.Header.Get("Retry-After")
	if retryAfter == "" {
		return 0
	}

	// Try to parse as seconds (simple integer)
	if seconds, err := strconv.Atoi(retryAfter); err == nil && seconds > 0 {
		return time.Duration(seconds) * time.Second
	}

	// Try to parse as HTTP date
	if t, err := http.ParseTime(retryAfter); err == nil {
		return time.Until(t)
	}

	return 0
}
