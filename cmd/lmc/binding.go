package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"lmtools/internal/core"
	"lmtools/internal/retry"
	"net/http"
	"strings"
)

// Recover once from the provider's explicit binding refusal. The rejected
// request produced no tool results. Retry the same request without old
// thinking, and remember that omission on the branch that receives the reply.
func (env *turnEnv) sendTask(ctx context.Context, client *retry.Client, req *http.Request, body []byte, w *core.PromptWindow, model string) (*http.Response, error) {
	send := func(r *http.Request) (*http.Response, error) {
		return sendWithRetry(env.observe(ctx, "task", model, nil), client, r)
	}
	resp, err := send(req)
	if err != nil || w == nil || w.Recovered || resp.StatusCode != 400 || !strings.HasSuffix(req.URL.Path, "/messages") {
		return resp, err
	}
	raw, readErr := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	_ = resp.Body.Close()
	if readErr != nil {
		return nil, readErr
	}
	resp.Body = io.NopCloser(bytes.NewReader(raw))
	msg := strings.ToLower(string(raw))
	if !strings.Contains(msg, "thinking") || (!strings.Contains(msg, "bound to a different") && !strings.Contains(msg, "prefix mismatch") && !strings.Contains(msg, "prefix_mismatch")) {
		return resp, nil
	}
	retryBody, ok := withoutBoundThinking(body)
	if !ok {
		return resp, nil
	}
	next := req.Clone(ctx)
	next.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(retryBody)), nil }
	next.Body, _ = next.GetBody()
	next.ContentLength = int64(len(retryBody))
	if err := env.cfg.Budget.Check(model); err != nil {
		return nil, err
	}
	w.Recovered = true
	w.Current.OmitThrough = w.Head
	w.Changed = true
	env.notifier.Warnf("The provider rejected earlier thinking. Retrying once without it on this branch.")
	logBuiltHTTPRequest(ctx, env.cfg, env.logDir, env.notifier, next, retryBody, "binding_retry_input")
	return send(next)
}

func withoutBoundThinking(body []byte) ([]byte, bool) {
	var request map[string]json.RawMessage
	var messages []map[string]json.RawMessage
	if json.Unmarshal(body, &request) != nil || json.Unmarshal(request["messages"], &messages) != nil {
		return nil, false
	}
	changed := false
	var kept []map[string]json.RawMessage
	for _, m := range messages {
		if string(m["role"]) == `"assistant"` {
			var parts []json.RawMessage
			if json.Unmarshal(m["content"], &parts) == nil {
				filtered := parts[:0]
				for _, part := range parts {
					var b struct{ Type string }
					if json.Unmarshal(part, &b) != nil {
						return nil, false
					}
					if b.Type == "thinking" || b.Type == "redacted_thinking" {
						changed = true
						continue
					}
					filtered = append(filtered, part)
				}
				if len(filtered) == 0 {
					continue
				}
				m["content"], _ = json.Marshal(filtered)
			}
		}
		kept = append(kept, m)
	}
	if !changed {
		return nil, false
	}
	request["messages"], _ = json.Marshal(kept)
	data, err := json.Marshal(request)
	return data, err == nil
}
