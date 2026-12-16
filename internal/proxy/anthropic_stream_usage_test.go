package proxy

import (
	"context"
	"encoding/json"
	"lmtools/internal/constants"
	"lmtools/internal/retry"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// startMessage is the message of an upstream message_start that reports the
// input and the cache counts.
const startMessage = `{"id":"msg_1","type":"message","role":"assistant","model":"claude-opus-4-7","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":1200,"cache_creation_input_tokens":100,"cache_read_input_tokens":512,"output_tokens":1}}`

// anthropicStream is an upstream Messages stream whose message_start carries
// message and whose message_delta carries deltaUsage.
func anthropicStream(message, deltaUsage string) string {
	return strings.Join([]string{
		`event: message_start`,
		`data: {"type":"message_start","message":` + message + `}`,
		``,
		`event: content_block_start`,
		`data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
		``,
		`event: content_block_delta`,
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hi"}}`,
		``,
		`event: content_block_stop`,
		`data: {"type":"content_block_stop","index":0}`,
		``,
		`event: message_delta`,
		`data: {"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":` + deltaUsage + `}`,
		``,
		`event: message_stop`,
		`data: {"type":"message_stop"}`,
		``,
	}, "\n")
}

// newAnthropicStreamTestServer is a proxy for the anthropic provider whose
// upstream answers every request with upstream.
func newAnthropicStreamTestServer(t *testing.T, upstream string) *Server {
	t.Helper()
	transport := roundTripFunc(func(*http.Request) (*http.Response, error) {
		return sseRoundTripResponse(upstream), nil
	})
	config := &Config{
		Provider:           constants.ProviderAnthropic,
		ProviderURL:        "http://anthropic.local",
		ProviderKeySet:     ProviderKeySet{AnthropicAPIKey: "test-key"},
		MaxRequestBodySize: fixtureMaxBodySize,
		SessionsDir:        t.TempDir(),
	}
	client := retry.NewClientWithTransport(10*time.Second, 0, &retryLoggerAdapter{ctx: context.Background()}, extractRequestLogger, transport)
	return NewTestServerDirectWithClient(t, config, client)
}

// relayedEvent sends a streamed Messages request for a claude model through a
// proxy for provider whose upstream answers with upstream, and returns the
// data of the one event of type event that the client gets.
func relayedEvent(t *testing.T, provider, upstream, event string) []byte {
	t.Helper()
	servers := map[string]func(*testing.T, string) *Server{
		constants.ProviderAnthropic: newAnthropicStreamTestServer,
		constants.ProviderArgo:      newArgoStreamTestServer,
	}
	server := servers[provider](t, upstream)
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{"model":"claude-opus-4-7","max_tokens":16,"stream":true,"messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("Content-Type", "application/json")
	w := newFlushableRecorder()
	server.ServeHTTP(w, req)

	var found []string
	sse := NewTestSSEScanner(strings.NewReader(w.Body.String()))
	for sse.Scan() {
		if sse.Event() == event {
			found = append(found, sse.Data())
		}
	}
	if len(found) != 1 {
		t.Fatalf("%s events = %q, want one; stream:\n%s", event, found, w.Body.String())
	}
	return []byte(found[0])
}

// A Messages client gets the usage of message_delta as the provider sent it:
// a count the provider left out stays out, and one it sent, zero or not,
// arrives as sent. A client that lets a later count replace an earlier one,
// as lmc does, would otherwise take a 0 the proxy wrote for the input.
func TestMessagesStreamRelaysMessageDeltaUsageAsSent(t *testing.T) {
	for _, tc := range []struct{ name, usage string }{
		{name: "input in message_start only", usage: `{"output_tokens":9}`},
		{name: "input restated", usage: `{"input_tokens":1200,"output_tokens":9}`},
		{name: "input reported as zero", usage: `{"input_tokens":0,"output_tokens":9}`},
		{name: "cache counts", usage: `{"input_tokens":1200,"cache_creation_input_tokens":100,"cache_read_input_tokens":0,"cache_creation":{"ephemeral_5m_input_tokens":0,"ephemeral_1h_input_tokens":100},"output_tokens":9}`},
	} {
		for _, provider := range []string{constants.ProviderAnthropic, constants.ProviderArgo} {
			t.Run(provider+"/"+tc.name, func(t *testing.T) {
				data := relayedEvent(t, provider, anthropicStream(startMessage, tc.usage), EventMessageDelta)
				var delta struct {
					Usage json.RawMessage `json:"usage"`
				}
				if err := json.Unmarshal(data, &delta); err != nil {
					t.Fatalf("message_delta %s: %v", data, err)
				}
				if err := compareCanonicalJSONBytes([]byte(tc.usage), delta.Usage); err != nil {
					t.Fatalf("message_delta usage: %v", err)
				}
			})
		}
	}
}

// A Messages client gets the message of message_start as the provider sent
// it: cache counts reported as 0 stay, so a cold request reads apart from a
// route that reports no cache counts, and a field the proxy does not know
// arrives too.
func TestMessagesStreamRelaysMessageStartAsSent(t *testing.T) {
	message := `{"id":"msg_1","type":"message","role":"assistant","model":"claude-opus-4-7","content":[],"stop_reason":null,"stop_sequence":null,"input_transformations":[],"usage":{"input_tokens":100,"cache_creation_input_tokens":0,"cache_read_input_tokens":0,"output_tokens":1}}`
	for _, provider := range []string{constants.ProviderAnthropic, constants.ProviderArgo} {
		t.Run(provider, func(t *testing.T) {
			data := relayedEvent(t, provider, anthropicStream(message, `{"output_tokens":9}`), EventMessageStart)
			var start struct {
				Message json.RawMessage `json:"message"`
			}
			if err := json.Unmarshal(data, &start); err != nil {
				t.Fatalf("message_start %s: %v", data, err)
			}
			if err := compareCanonicalJSONBytes([]byte(message), start.Message); err != nil {
				t.Fatalf("message_start message: %v", err)
			}
		})
	}
}

// The proxy's own input count comes from message_start and stays when
// message_delta reports the output alone.
func TestAnthropicStreamRelayKeepsTheInputOfMessageStart(t *testing.T) {
	handler, err := NewAnthropicStreamHandler(newFlushableRecorder(), "claude-opus-4-7", context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := (&Server{}).parseAnthropicStream(strings.NewReader(anthropicStream(startMessage, `{"output_tokens":9}`)), handler); err != nil {
		t.Fatal(err)
	}
	if handler.state.InputTokens != 1200 || handler.state.OutputTokens != 9 {
		t.Fatalf("handler counts input %d and output %d, want 1200 and 9", handler.state.InputTokens, handler.state.OutputTokens)
	}
}

func TestMessagesJSONKeepsReportedUsage(t *testing.T) {
	for _, provider := range []string{"anthropic", "argo"} {
		t.Run(provider, func(t *testing.T) {
			for _, usage := range []string{
				`{"output_tokens":9}`,
				`{"input_tokens":0,"output_tokens":0,"cache_read_input_tokens":0,"cache_creation_input_tokens":0,"output_tokens_details":{"thinking_tokens":0}}`,
				`{"input_tokens":7,"cache_creation":{"ephemeral_5m_input_tokens":1,"ephemeral_1h_input_tokens":0},"future":{"count":0}}`,
			} {
				tr := roundTripFunc(func(*http.Request) (*http.Response, error) {
					return jsonRoundTripResponse(200, json.RawMessage(`{"id":"msg_1","role":"assistant","model":"served","type":"message","content":[{"type":"tool_use","id":"t","name":"lookup","input":{"n":9007199254740993}}],"input_transformations":[],"usage":`+usage+`}`)), nil
				})
				client := retry.NewClientWithTransport(time.Second, 0, &retryLoggerAdapter{ctx: t.Context()}, extractRequestLogger, tr)
				server := NewTestServerDirectWithClient(t, &Config{Provider: provider, ArgoUser: "mock", ProviderKeySet: ProviderKeySet{AnthropicAPIKey: "mock"}, ProviderURL: "http://mock.invalid", SessionsDir: t.TempDir()}, client)
				r := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{"model":"claude-test","max_tokens":10,"messages":[{"role":"user","content":"hi"}]}`))
				w := httptest.NewRecorder()
				server.ServeHTTP(w, r)
				var reply struct {
					Model string
					Usage json.RawMessage
				}
				if err := json.Unmarshal(w.Body.Bytes(), &reply); err != nil || reply.Model != "claude-test" {
					t.Fatalf("reply %s: %v", w.Body, err)
				}
				if !strings.Contains(w.Body.String(), `"n":9007199254740993`) || !strings.Contains(w.Body.String(), `"input_transformations":[]`) {
					t.Fatalf("changed tool input or dropped metadata: %s", w.Body)
				}
				if err := compareCanonicalJSONBytes([]byte(usage), reply.Usage); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestConvertedStreamCountsIncludeCachedInput(t *testing.T) {
	for _, path := range []string{"/v1/chat/completions", "/v1/responses"} {
		server := newAnthropicStreamTestServer(t, anthropicStream(startMessage, `{"output_tokens":9}`))
		req := map[string]any{"model": "claude-test", "stream": true}
		count := `"input_tokens":1812`
		if path == "/v1/chat/completions" {
			req["stream_options"] = map[string]any{"include_usage": true}
			req["messages"] = []map[string]any{{"role": "user", "content": "hi"}}
			count = `"prompt_tokens":1812`
		} else {
			req["input"] = "hi"
		}
		status, body := requestJSONStatus(t, server, http.MethodPost, path, req)
		for _, want := range []string{count, `"cached_tokens":512`, `"cache_write_tokens":100`, `"total_tokens":1821`} {
			if status != 200 || !strings.Contains(string(body), want) {
				t.Fatalf("%s missing %s: %d %s", path, want, status, body)
			}
		}
	}
}

func TestChatCacheBreakdownRoundTrip(t *testing.T) {
	for _, raw := range []string{
		`{"cached_tokens":0,"cache_write_tokens":4123}`,
		`{"cached_tokens":4123,"cache_write_tokens":0}`,
		`{"cached_tokens":4000,"cache_write_tokens":123}`,
	} {
		var details OpenAITokenDetails
		if err := json.Unmarshal([]byte(raw), &details); err != nil {
			t.Fatal(err)
		}
		messages := OpenAIUsageToAnthropic(&OpenAIUsage{PromptTokens: 4126, CompletionTokens: 4, PromptTokensDetails: &details})
		if messages.InputTokens != 3 {
			t.Fatal(messages)
		}
		responses := openAIUsageToResponsesUsage(AnthropicUsageToOpenAI(messages))
		got, err := json.Marshal(responses.InputTokensDetails)
		if err != nil || string(got) != raw || responses.InputTokens != 4126 || responses.TotalTokens != 4130 {
			t.Fatalf("cache details %s, usage %+v, err %v", got, responses, err)
		}
	}
	read := 101
	bad := OpenAIUsageToAnthropic(&OpenAIUsage{PromptTokens: 100, PromptTokensDetails: &OpenAITokenDetails{CachedTokens: &read}})
	if bad.InputTokens != 100 || bad.CacheReadInputTokens != nil {
		t.Fatal(bad)
	}
}
