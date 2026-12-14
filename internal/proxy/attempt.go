package proxy

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"lmtools/internal/attempt"
	"lmtools/internal/constants"
	"lmtools/internal/logger"
	"lmtools/internal/retry"
	"net/http"
	"sync/atomic"
)

// The request counter belongs to the proxy. X-Request-ID can be supplied
// by a client and may be shared by several unrelated requests.
type attemptLog struct {
	id                 int64
	route, model, hash string
	size               int
	next               atomic.Int64
	maxResponse        int64
	emit               func(attemptRecord)
}
type attemptKey struct{}

func requestAttempts(ctx context.Context) *attemptLog {
	l, _ := ctx.Value(attemptKey{}).(*attemptLog)
	return l
}

func withAttemptLog(ctx context.Context, route string, cfg *Config) context.Context {
	id, _ := ctx.Value(logger.RequestCounterKey{}).(int64)
	log := logger.From(ctx)
	l := &attemptLog{id: id, route: route, maxResponse: constants.DefaultMaxResponseBodySize}
	if cfg != nil && cfg.MaxResponseBodySize > 0 {
		l.maxResponse = cfg.MaxResponseBodySize
	}
	l.setBody(nil)
	l.emit = func(rec attemptRecord) {
		data, err := json.Marshal(rec)
		if err != nil {
			log.Errorf("Failed to encode attempt: %v", err)
			return
		}
		log.Infof("provider_attempt %s", data)
	}
	return retry.WithAttemptObserver(context.WithValue(ctx, attemptKey{}, l), l.begin)
}

func (l *attemptLog) setBody(body []byte) {
	sum := sha256.Sum256(body)
	l.hash = hex.EncodeToString(sum[:])
	l.size = len(body)
}

type attemptRecord = attempt.Record

func (l *attemptLog) begin(req *http.Request, provider string) func(*http.Response, error) {
	return attempt.Observe(req, attempt.Record{
		RequestID: l.id, Attempt: l.next.Add(1), BodySHA256: l.hash, BodyBytes: l.size,
		Provider: provider, Route: l.route, Path: req.URL.EscapedPath(), Model: l.model,
	}, l.maxResponse, l.emit)
}
