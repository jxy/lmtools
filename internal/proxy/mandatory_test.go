package proxy

import (
	"encoding/json"
	"fmt"
	"io"
	"lmtools/internal/retry"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestMandatoryChoiceAtEndpoints(t *testing.T) {
	for _, provider := range []string{"openai", "google", "anthropic"} {
		for _, stream := range []bool{true, false} {
			for _, tc := range []struct{ path, fields string }{
				{"messages", `"max_tokens":12,"messages":[{"role":"user","content":"test"}],"tools":[{"name":"f","input_schema":{"type":"object"}}],"tool_choice":{"type":"any"}`},
				{"chat/completions", `"messages":[{"role":"user","content":"test"}],"tools":[{"type":"function","function":{"name":"f","parameters":{"type":"object"}}}],"tool_choice":"required"`},
				{"responses", `"input":"test","tools":[{"type":"function","name":"f","parameters":{"type":"object"}}],"tool_choice":"required"`},
			} {
				t.Run(fmt.Sprintf("%s/%s/%t", tc.path, provider, stream), func(t *testing.T) {
					var upstream []byte
					client := retry.NewClientWithTransport(time.Second, 0, &retryLoggerAdapter{ctx: t.Context()}, extractRequestLogger, roundTripFunc(func(r *http.Request) (*http.Response, error) {
						upstream, _ = io.ReadAll(r.Body)
						return jsonRoundTripResponse(400, map[string]string{"error": "stop after capture"}), nil
					}))
					cfg := &Config{Provider: provider, ProviderURL: "http://mock.invalid/v1", ChatCompletions: true, SessionsDir: t.TempDir(), ProviderKeySet: ProviderKeySet{AnthropicAPIKey: "local", OpenAIAPIKey: "local", GoogleAPIKey: "local"}}
					srv := NewTestServerDirectWithClient(t, cfg, client)
					body := fmt.Sprintf(`{"model":"example","stream":%t,%s}`, stream, tc.fields)
					req := httptest.NewRequest("POST", "/v1/"+tc.path, strings.NewReader(body))
					w := httptest.NewRecorder()
					srv.ServeHTTP(w, req)
					var payload struct {
						Choice json.RawMessage  `json:"tool_choice"`
						Config GoogleToolConfig `json:"toolConfig"`
					}
					if err := json.Unmarshal(upstream, &payload); err != nil {
						t.Fatalf("%v: %s", err, w.Body)
					}
					switch provider {
					case "google":
						if payload.Config.FunctionCallingConfig.Mode != "ANY" {
							t.Fatalf("%s", upstream)
						}
					case "openai":
						if string(payload.Choice) != `"required"` {
							t.Fatalf("%s", upstream)
						}
					case "anthropic":
						if string(payload.Choice) != `{"type":"any"}` {
							t.Fatalf("%s", upstream)
						}
					}
				})
			}
		}
	}
}
