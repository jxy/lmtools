package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"lmtools/internal/core"
	lmerrors "lmtools/internal/errors"
	"lmtools/internal/providers"
	"net/http"
	"strings"
)

// Count exactly the Messages input that the sizing generation would
// have carried. Keep raw subtrees for signed blocks and numeric tool input.
func (env *turnEnv) providerCount(ctx context.Context, cfg core.RequestOptions, original *http.Request, data []byte, op string, pending *core.Maintenance) (int, bool, error) {
	endpoint, err := providers.ResolveCountTokensURL(cfg.Provider, cfg.ProviderURL, cfg.Env, core.EffectiveChatModel(cfg))
	if err != nil {
		return 0, false, err
	}
	var fields map[string]json.RawMessage
	if err = json.Unmarshal(data, &fields); err != nil {
		return 0, false, err
	}
	for k := range fields {
		switch k {
		case "model", "system", "messages", "tools", "tool_choice", "thinking", "output_config":
		default:
			delete(fields, k)
		}
	}
	body, err := json.Marshal(fields)
	if err != nil {
		return 0, false, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return 0, false, err
	}
	if req.URL.Scheme != original.URL.Scheme || req.URL.Host != original.URL.Host {
		return 0, false, fmt.Errorf("count_tokens endpoint does not match the Messages origin")
	}
	req.Header = original.Header.Clone()
	logBuiltHTTPRequest(ctx, env.cfg, env.logDir, env.notifier, req, body, strings.TrimSuffix(op, "_input")+"_count_input")
	before := env.usage.sent
	resp, err := sendWithRetry(env.usage.observe(ctx), newRetryClient(ctx, env.cfg), req)
	// Counts describe a future prompt, never a generation.
	n := env.usage.sent - before
	pending.Sizing.Attempts += n
	env.usage.maintenance.Sizing.Attempts += n
	if err != nil {
		return 0, false, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 65537))
	if err != nil {
		return 0, false, err
	}
	if len(raw) > 65536 {
		return 0, false, fmt.Errorf("oversized count_tokens reply")
	}
	switch resp.StatusCode {
	case 404, 405, 501:
		return 0, false, nil
	case 200:
	default:
		return 0, false, lmerrors.NewHTTPError(resp.StatusCode, string(raw))
	}
	switch source := resp.Header.Get("X-Lmtools-Token-Count"); source {
	case "estimated":
		return 0, false, nil
	case "", "provider":
	default:
		return 0, false, fmt.Errorf("unexpected token count source %q", source)
	}
	var result struct {
		Input *int `json:"input_tokens"`
	}
	if json.Unmarshal(raw, &result) != nil || result.Input == nil || *result.Input <= 0 {
		return 0, false, fmt.Errorf("missing or invalid provider input count")
	}
	env.notifier.Infof("Provider input count: %d", *result.Input)
	return *result.Input, true, nil
}
