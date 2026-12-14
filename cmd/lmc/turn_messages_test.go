package main

import (
	"fmt"
	"io"
	"lmtools/internal/core"
	"lmtools/internal/proxy"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestMessagesStreamAuthorizesOnlyCompleteCalls(t *testing.T) {
	const (
		empty    = `{"type":"input_json_delta","partial_json":""}`
		explicit = `{"type":"input_json_delta","partial_json":"{}"}`
	)
	cases := []struct {
		name, delta, terminal string
		wantCall              bool
	}{
		{"no_delta", "", "tool_use", true},
		{"empty_string", empty, "tool_use", true},
		{"whitespace", `{"type":"input_json_delta","partial_json":" \n"}`, "tool_use", true},
		{"explicit_object", explicit, "tool_use", true},
		{"incomplete_inner_json", `{"type":"input_json_delta","partial_json":"{\"a\":"}`, "tool_use", false},
		{"malformed_event", `{"type":"input_json_delta","partial_json":"unfinished`, "tool_use", false},
		{"wrong_type", `{"type":"input_json_delta","partial_json":7}`, "tool_use", false},
		{"null", `{"type":"input_json_delta","partial_json":null}`, "tool_use", false},
		{"missing_field", `{"type":"input_json_delta"}`, "tool_use", false},
		{"eof_after_block", "", "eof", false},
		{"error_after_block", "", "error", false},
		{"eof_after_delta", "", "no_message_stop", false},
		{"output_limit", "", "max_tokens", false},
		{"context_limit", "", "model_context_window_exceeded", false},
		{"refused", "", "refusal", false},
		{"explicit_then_eof", explicit, "eof", false},
		{"explicit_then_error", explicit, "error", false},
		{"explicit_then_limit", explicit, "max_tokens", false},
		{"second_tool_failed", explicit, "bad_second", false},
		{"missing_tool_stop_reason", explicit, "", false},
		{"wrong_block_index", explicit, "wrong_index", false},
		{"late_delta", "", "late", false},
		{"duplicate_id", "", "reused_id", false},
		{"duplicate_index", "", "reused_index", false},
		{"early_reason", "", "premature", false},
		{"mismatched_type", "", "mismatch", false},
		{"unfinished_text", "", "unclosed", false},
		{"non_object", `{"type":"input_json_delta","partial_json":"null"}`, "tool_use", false},
	}
	for _, route := range []string{"direct", "anthropic", "argo", "no-session"} {
		for _, tc := range cases {
			t.Run(route+"/"+tc.name, func(t *testing.T) {
				var requests atomic.Int32
				backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					_, _ = io.Copy(io.Discard, r.Body)
					w.Header().Set("Content-Type", "text/event-stream")
					emit := func(name, payload string) { _, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", name, payload) }
					emit("message_start", `{"type":"message_start","message":{"id":"msg_local","model":"claude-test","role":"assistant","type":"message","content":[],"usage":{"input_tokens":10,"output_tokens":1}}}`)
					if requests.Add(1) > 1 {
						emit("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`)
						emit("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"done"}}`)
						emit("content_block_stop", `{"type":"content_block_stop","index":0}`)
						emit("message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":2}}`)
						emit("message_stop", `{"type":"message_stop"}`)
						return
					}
					emit("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"toolu_local","name":"mcp__fake__ping","input":{}}}`)
					if tc.delta != "" {
						emit("content_block_delta", `{"type":"content_block_delta","index":0,"delta":`+tc.delta+`}`)
					}
					if tc.terminal == "premature" {
						emit("message_delta", `{"type":"message_delta","delta":{"stop_reason":"tool_use"}}`)
					}
					if tc.terminal == "wrong_index" {
						emit("content_block_stop", `{"type":"content_block_stop","index":2}`)
					} else {
						emit("content_block_stop", `{"type":"content_block_stop","index":0}`)
					}
					reason := tc.terminal
					switch reason {
					case "late":
						emit("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{}"}}`)
						reason = "tool_use"
					case "mismatch":
						emit("message_delta", `{"type":"error","error":{"message":"interrupted"}}`)
						reason = "tool_use"
					case "unclosed":
						emit("content_block_start", `{"type":"content_block_start","index":1,"content_block":{"type":"text","text":""}}`)
						reason = "tool_use"
					case "reused_id", "reused_index":
						index, id := 1, "toolu_local"
						if reason == "reused_index" {
							index, id = 0, "another"
						}
						emit("content_block_start", fmt.Sprintf(`{"type":"content_block_start","index":%d,"content_block":{"type":"tool_use","id":%q,"name":"mcp__fake__ping","input":{}}}`, index, id))
						emit("content_block_stop", fmt.Sprintf(`{"type":"content_block_stop","index":%d}`, index))
						reason = "tool_use"
					case "bad_second":
						emit("content_block_start", `{"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"toolu_other","name":"mcp__fake__ping","input":{}}}`)
						emit("content_block_delta", `{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":null}}`)
						emit("content_block_stop", `{"type":"content_block_stop","index":1}`)
						reason = "tool_use"
					case "wrong_index", "premature":
						reason = "tool_use"
					case "error":
						emit("error", `{"type":"error","error":{"type":"overloaded_error","message":"mock interruption"}}`)
						return
					case "eof":
						return
					case "no_message_stop":
						reason = "tool_use"
					}
					emit("message_delta", fmt.Sprintf(`{"type":"message_delta","delta":{"stop_reason":%q},"usage":{"output_tokens":5}}`, reason))
					if tc.terminal != "no_message_stop" {
						emit("message_stop", `{"type":"message_stop"}`)
					}
				}))
				defer backend.Close()
				url := backend.URL
				if route == "anthropic" || route == "argo" {
					handler, err := proxy.NewServer(&proxy.Config{
						Provider: route, ProviderURL: backend.URL + "/v1",
						MaxRequestBodySize: 4 << 20, MaxResponseBodySize: 4 << 20, SessionsDir: t.TempDir(),
						ProviderKeySet: proxy.ProviderKeySet{AnthropicAPIKey: "mock"}, ArgoUser: "mock",
					})
					if err != nil {
						t.Fatal(err)
					}
					gateway := httptest.NewServer(handler)
					defer gateway.Close()
					url = gateway.URL
				}
				flags := []string{"-provider", "anthropic", "-model", "claude-test", streamOn, "-tool", "-tool-auto-approve"}
				if route == "no-session" {
					flags = append(flags, "-no-session")
				}
				te := newTurnTestEnvAt(t, url, flags...)
				tool := &pingTool{}
				core.ApplyMCP(&te.opts, tool)
				outcome, err := runTurn(t.Context(), te.env, te.opts, turnInput{text: "Please ping the server."})
				if !tc.wantCall && outcome.Session != nil {
					for _, msg := range historyOf(t, outcome.Session) {
						for _, b := range msg.Blocks {
							if _, ok := b.(core.ToolUseBlock); ok {
								t.Error("failed batch left a resumable tool call")
							}
						}
					}
				}
				tool.mu.Lock()
				defer tool.mu.Unlock()
				n := requests.Load()
				if tc.wantCall {
					if err != nil || n != 2 || len(tool.args) != 1 || strings.TrimSpace(tool.args[0]) != "{}" {
						t.Errorf("expected a single call with {} and a follow-up, got err=%v calls=%q requests=%d", err, tool.args, n)
					}
				} else if err == nil || len(tool.args) != 0 || n != 1 {
					t.Errorf("expected the turn to fail before execution, got err=%v calls=%q requests=%d", err, tool.args, n)
				}
			})
		}
	}
}

// Each wire must reach the executor once and persist the tool result.
func TestStreamedParameterlessMCPToolAcrossWires(t *testing.T) {
	for _, tc := range []struct{ provider, shape, first, last string }{
		{"anthropic", "messages", `event: message_start
data: {"type":"message_start","message":{"id":"m","role":"assistant","content":[]}}

event: content_block_start
data: {"type":"content_block_start","index":0,"content_block":{"type":"tool_use","name":"mcp__fake__ping","id":"t","input":{}}}

event: content_block_stop
data: {"type":"content_block_stop","index":0}

event: message_delta
data: {"type":"message_delta","delta":{"stop_reason":"tool_use"}}

event: message_stop
data: {"type":"message_stop"}

`, `event: content_block_start
data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":"done"}}

event: content_block_stop
data: {"type":"content_block_stop","index":0}

event: message_delta
data: {"type":"message_delta","delta":{"stop_reason":"end_turn"}}

event: message_stop
data: {"type":"message_stop"}

`},
		{"openai", "chat", `data: {"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"t","type":"function","function":{"name":"mcp__fake__ping","arguments":""}}]},"finish_reason":"tool_calls"}]}

data: [DONE]

`, `data: {"choices":[{"index":0,"delta":{"content":"done"},"finish_reason":"stop"}]}

data: [DONE]

`},
		{"openai", "responses", `data: {"type":"response.completed","response":{"model":"gpt-test","status":"completed","output":[{"id":"fc_1","type":"function_call","call_id":"t","name":"mcp__fake__ping","arguments":"","status":"completed"}]}}

`, `data: {"type":"response.completed","response":{"model":"gpt-test","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"done"}]}]}}

`},
	} {
		t.Run(tc.shape, func(t *testing.T) {
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				body, _ := io.ReadAll(r.Body)
				if requests.Add(1) == 1 {
					_, _ = io.WriteString(w, tc.first)
					return
				}
				if !strings.Contains(string(body), "pong") {
					t.Errorf("missing result in follow-up %s", body)
				}
				_, _ = io.WriteString(w, tc.last)
			}))
			defer server.Close()
			flags := []string{"-provider", tc.provider, streamOn, "-tool", "-tool-auto-approve"}
			if tc.shape == "responses" {
				flags = append(flags, responsesOn)
			}
			te := newTurnTestEnvAt(t, server.URL, flags...)
			tool := &pingTool{}
			core.ApplyMCP(&te.opts, tool)
			_, err := runTurn(t.Context(), te.env, te.opts, turnInput{text: "ping"})
			if err != nil || len(tool.args) != 1 || tool.args[0] != "{}" || requests.Load() != 2 {
				t.Fatalf("calls=%v, requests=%d, err=%v", tool.args, requests.Load(), err)
			}
		})
	}
}
