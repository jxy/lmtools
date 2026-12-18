package main

import (
	"fmt"
	"io"
	"lmtools/internal/core"
	"lmtools/internal/mcp"
	"lmtools/internal/workingcontext"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestRequestedHandoffAcrossWires(t *testing.T) {
	for _, mode := range []string{"messages", "chat", "responses", "messages-fallback"} {
		t.Run(mode, func(t *testing.T) {
			wire, _, fallback := strings.Cut(mode, "-")
			var sends atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				data, _ := io.ReadAll(r.Body)
				n := sends.Add(1)
				w.Header().Set("Content-Type", "application/json")
				if n == 1 {
					var first string
					switch wire {
					case "messages":
						first = `{"stop_reason":"tool_use","content":[{"type":"tool_use","id":"h","name":"mcp__history__request_compaction","input":{}}]}`
					case "responses":
						first = `{"status":"completed","output":[{"type":"function_call","call_id":"h","name":"mcp__history__request_compaction","arguments":"{}"}]}`
					default:
						first = `{"choices":[{"finish_reason":"tool_calls","message":{"role":"assistant","tool_calls":[{"id":"h","type":"function","function":{"name":"mcp__history__request_compaction","arguments":"{}"}}]}}]}`
					}
					_, _ = io.WriteString(w, first)
					return
				}
				answer := "HANDOFF-MARK"
				if n == 2 && fallback {
					answer = ""
				}
				if n == 3 {
					body := string(data)
					if !strings.Contains(body, "handoff_after_batch") || !strings.Contains(body, "Continue the task whether") {
						t.Errorf("missing decision or continuation instruction on %s", wire)
					}
					if strings.Contains(body, "HANDOFF-MARK") == fallback || strings.Contains(body, "Completed tool batch.") == fallback {
						t.Errorf("unexpected projection on %s", mode)
					}
					answer = "done"
				}
				switch wire {
				case "messages":
					_, _ = fmt.Fprintf(w, `{"stop_reason":"end_turn","content":[{"type":"text","text":%q}]}`, answer)
				case "responses":
					_, _ = fmt.Fprintf(w, `{"status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":%q}]}]}`, answer)
				default:
					_, _ = fmt.Fprintf(w, `{"choices":[{"finish_reason":"stop","message":{"role":"assistant","content":%q}}]}`, answer)
				}
			}))
			defer server.Close()
			flags := []string{"-tool", "-tool-auto-approve", "-context-policy", "handoff", "-context-early-cuts", "-context-trigger", "1500", "-context-window", "32768"}
			if wire == "messages" {
				flags = append(flags, "-provider", "anthropic", "-model", "claude-test")
			}
			if wire == "responses" {
				flags = append(flags, responsesOn)
			}
			te := newTurnTestEnvAt(t, server.URL, flags...)
			core.ApplyMCP(&te.opts, workingcontext.NewTools(nil, &mcp.ServerConfig{Name: "history"}, te.opts.Context.Settings, 0, te.env.notifier.Warnf))
			out, err := runTurn(t.Context(), te.env, te.opts, turnInput{text: strings.Repeat("question ", 200)})
			if err != nil || sends.Load() != 3 {
				t.Fatalf("%v sends=%d", err, sends.Load())
			}
			h, err := te.env.store.History(out.Session.Ref())
			if err != nil {
				t.Fatal(err)
			}
			if !h.Contents[len(h.Contents)-2].Blocks[0].(core.ToolResultBlock).Handoff {
				t.Fatal("receipt did not survive reload")
			}
		})
	}
}
