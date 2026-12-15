package main

import (
	"encoding/json"
	"lmtools/internal/core"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestProviderSizing(t *testing.T) {
	for _, tc := range []struct {
		provider, mode    string
		probes, generated int32
	}{
		{"anthropic", "provider", 2, 0}, {"argo", "provider", 2, 0}, {"anthropic", "estimated", 1, 2}, {"anthropic", "missing", 1, 2}, {"anthropic", "invalid", 2, 0}, {"anthropic", "forbidden", 2, 0}, {"openai", "other", 0, 2},
	} {
		t.Run(tc.provider+"/"+tc.mode, func(t *testing.T) {
			var probes, generated atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if !strings.HasSuffix(r.URL.Path, "/count_tokens") {
					generated.Add(1)
					if tc.provider == "openai" {
						_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"OK"},"finish_reason":"stop"}],"usage":{"prompt_tokens":42,"completion_tokens":1}}`))
					} else {
						_, _ = w.Write([]byte(`{"content":[{"type":"text","text":"OK"}],"usage":{"input_tokens":42,"output_tokens":1}}`))
					}
					return
				}
				var body map[string]json.RawMessage
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
				}
				if probes.Add(1) == 1 && len(body["tools"]) == 0 {
					t.Error("native segment lost tools")
				}
				if len(body["messages"]) == 0 || body["max_tokens"] != nil || body["stream"] != nil || body["cache_control"] != nil {
					t.Errorf("invalid counter body %s", body)
				}
				switch tc.mode {
				case "missing":
					w.WriteHeader(404)
					return
				case "forbidden":
					w.WriteHeader(403)
					return
				case "invalid":
					_, _ = w.Write([]byte(`{"input_tokens":null}`))
					return
				case "estimated":
					w.Header().Set("X-Lmtools-Token-Count", "estimated")
					_, _ = w.Write([]byte(`{"input_tokens":1}`))
					return
				}
				_, _ = w.Write([]byte(`{"input_tokens":42}`))
			}))
			defer srv.Close()
			flags := []string{"-model", "claude-test", "-provider", tc.provider, "-tool", "-context-count", "provider"}
			if tc.provider == "argo" {
				flags = append(flags, "-argo-user", "fixture")
			}
			te := newTurnTestEnvAt(t, srv.URL, flags...)
			e := newContextWindow(te.env, te.opts)
			for i := range 2 {
				var n int
				var err error
				if i == 0 {
					n, err = e.CountMessages(t.Context(), []core.TypedMessage{core.NewTextMessage("user", "test")})
				} else {
					n, err = e.CountText(t.Context(), "piece")
				}
				if tc.mode == "invalid" || tc.mode == "forbidden" {
					if err == nil {
						t.Fatal("accepted invalid count")
					}
				} else if n != 42 || err != nil {
					t.Fatalf("got %v, %v", n, err)
				}
			}
			total := te.env.usage.total()
			if probes.Load() != tc.probes || generated.Load() != tc.generated || total.Attempts != int(tc.probes+tc.generated) || total.Input != 42*int64(tc.generated) {
				t.Fatal(probes.Load(), generated.Load(), total)
			}
		})
	}
}
