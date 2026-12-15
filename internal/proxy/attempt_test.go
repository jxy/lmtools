package proxy

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"lmtools/internal/logger"
	"lmtools/internal/retry"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestAttemptRecordsThroughProxy(t *testing.T) {
	const credential = "dummy-secret-key"
	const prompt = "private question for the mock"
	const messages = `"messages":[{"role":"user","content":"private question for the mock"}]`
	const chatJSON = `{"id":"c","model":"gpt-test","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":1,"prompt_tokens_details":{"cached_tokens":0}}}`
	const chatSSE = "data: " + `{"id":"c","model":"gpt-test","choices":[{"index":0,"delta":{"content":"ok"},"finish_reason":"stop"}]}` + "\n\ndata: " + `{"model":"gpt-test","choices":[],"usage":{"prompt_tokens":10,"completion_tokens":1}}` + "\n\ndata: [DONE]\n\n"
	const responsesJSON = `{"id":"resp_1","object":"response","status":"completed","model":"gpt-test","output":[],"usage":{"input_tokens":10,"output_tokens":1,"output_tokens_details":{"reasoning_tokens":0}}}`
	const responsesSSE = "event: response.output_text.delta\ndata: " + `{"type":"response.output_text.delta","delta":"ok"}` + "\n\nevent: response.completed\ndata: " + `{"type":"response.completed","response":` + responsesJSON + "}\n\n"
	for _, tc := range []struct{ provider, path, wire, model, fields, jsonReply, events string }{
		{"anthropic", "messages", "messages", "claude-test", messages, startMessage, anthropicStream(startMessage, `{"output_tokens":9}`)},
		{"argo", "messages", "messages", "claude-test", messages, startMessage, anthropicStream(startMessage, `{"output_tokens":9}`)},
		{"openai", "responses", "responses", "gpt-test", `"input":"private question for the mock"`, responsesJSON, responsesSSE},
		{"argo", "responses", "responses", "gpt-test", `"input":"private question for the mock"`, responsesJSON, responsesSSE},
		{"openai", "chat/completions", "chat", "gpt-test", messages, chatJSON, chatSSE},
		{"argo", "chat/completions", "chat", "gpt-test", messages, chatJSON, chatSSE},
		{"anthropic", "chat/completions", "messages", "claude-test", messages, startMessage, anthropicStream(startMessage, `{"output_tokens":9}`)},
	} {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/%s/%v", tc.provider, tc.path, stream), func(t *testing.T) {
				cfg := &Config{LogAttempts: true, Provider: tc.provider, ProviderURL: "http://mock.invalid/v1", ProviderKeySet: ProviderKeySet{AnthropicAPIKey: credential, OpenAIAPIKey: credential}, ArgoUser: credential, SessionsDir: t.TempDir()}
				n := 0
				client := retry.NewClientForTesting(time.Second, 1, &retryLoggerAdapter{ctx: t.Context()}, extractRequestLogger)
				client.GetHTTPClient().Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
					n++
					var resp *http.Response
					switch {
					case n == 1:
						resp = jsonRoundTripResponse(503, json.RawMessage(`{"error":{"message":"busy"}}`))
					case stream:
						resp = sseRoundTripResponse(tc.events)
					default:
						resp = jsonRoundTripResponse(200, json.RawMessage(tc.jsonReply))
					}
					resp.Request = r
					return resp, nil
				})
				srv := NewProxyMiddleware(NewTestServerDirectWithClient(t, cfg, client), cfg)
				body := fmt.Sprintf(`{"model":%q,"stream":%v,%s}`, tc.model, stream, tc.fields)
				req := httptest.NewRequest("POST", "/v1/"+tc.path, strings.NewReader(body))
				req.Header.Set("Content-Type", "application/json")
				w := newFlushableRecorder()
				logs := captureStderrWithLevel(t, "info", func() { srv.ServeHTTP(w, req) })
				var records []attemptRecord
				for line := range strings.SplitSeq(logs, "\n") {
					_, data, ok := strings.Cut(line, "provider_attempt ")
					if !ok {
						continue
					}
					var r attemptRecord
					if err := json.Unmarshal([]byte(data), &r); err != nil {
						t.Fatal(err)
					}
					records = append(records, r)
				}
				if strings.Contains(logs, credential) || strings.Contains(logs, prompt) {
					t.Fatal("private data in INFO log")
				}
				if n != 2 || len(records) != n || w.Code != 200 {
					t.Fatalf("attempts=%d status=%d body=%s logs=%s", n, w.Code, w.Body, logs)
				}
				first, last := records[0], records[1]
				if first.RequestID == 0 || first.RequestID != last.RequestID || first.Attempt != 1 || last.Attempt != 2 || first.Status != 503 || first.UsageState != "unknown" || first.Failure != "http_error" || last.Status != 200 || last.UsageState != "final" || last.Model != tc.model || last.ServedModel == "" || last.Wire != tc.wire || last.FirstByte == nil || last.LastByte == nil || last.BodySHA256 != fmt.Sprintf("%x", sha256.Sum256([]byte(body))) || last.Stream != stream {
					t.Fatalf("first=%+v last=%+v", first, last)
				}
				if stream && (last.ContentEvents != 1 || last.Terminal == "") {
					t.Fatalf("stream=%+v", last)
				}
				if stream && (tc.wire == "responses" || tc.wire == "chat") && w.Body.String() != tc.events {
					t.Fatalf("changed relay %q", w.Body)
				}
				if tc.wire == "messages" && (last.Usage["input_tokens"] != float64(1200) || stream && last.Usage["output_tokens"] != float64(9)) {
					t.Fatal(last.Usage)
				}
			})
		}
	}
}

func TestAttemptKeepsPartialUsageOnError(t *testing.T) {
	for _, tail := range []string{"", "event: error\ndata: {\"type\":\"error\"}\n\n"} {
		ctx := withAttemptLog(logger.WithNewRequestCounter(t.Context()), "/v1/messages", nil)
		l := requestAttempts(ctx)
		var records []attemptRecord
		l.emit = func(r attemptRecord) { records = append(records, r) }
		req := httptest.NewRequestWithContext(ctx, "POST", "/v1/messages", nil)
		resp := sseRoundTripResponse("event: message_start\ndata: " + `{"message":{"usage":{"cache_read_input_tokens":0,"cache_creation":{"ephemeral_1h_input_tokens":0,"ephemeral_5m_input_tokens":20},"untrusted":"secret"}}}` + "\n\n" + tail)
		l.begin(req, "argo")(resp, nil)
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		if len(records) != 1 || records[0].Failure == "" || records[0].UsageState != "partial" {
			t.Fatalf("%+v", records)
		}
		data, _ := json.Marshal(records[0].Usage)
		if string(data) != `{"cache_creation":{"ephemeral_1h_input_tokens":0,"ephemeral_5m_input_tokens":20},"cache_read_input_tokens":0}` {
			t.Fatal(string(data))
		}
	}
}

func TestAttemptTransportErrorAndEarlyClose(t *testing.T) {
	ctx := withAttemptLog(logger.WithNewRequestCounter(t.Context()), "/v1/messages", nil)
	l := requestAttempts(ctx)
	var records []attemptRecord
	l.emit = func(r attemptRecord) { records = append(records, r) }
	req := httptest.NewRequestWithContext(ctx, "POST", "/v1/messages?key=do-not-record", nil)
	l.begin(req, "anthropic")(nil, io.ErrClosedPipe)
	resp := sseRoundTripResponse("event: message_start\ndata: " + `{"type":"message_start","message":{"usage":{"input_tokens":0}}}` + "\n\n")
	l.begin(req, "anthropic")(resp, nil)
	if _, err := resp.Body.Read(make([]byte, 1024)); err != nil {
		t.Fatal(err)
	}
	if err := resp.Body.Close(); err != nil {
		t.Fatal(err)
	}
	if len(records) != 2 || records[0].Status != 0 || records[0].Failure != "transport_error" || records[0].FirstByte != nil || records[0].Path != "/v1/messages" || records[1].Failure != "closed_early" || records[1].UsageState != "partial" || records[1].Usage["input_tokens"] != int64(0) {
		t.Fatalf("records: %+v", records)
	}
}

func TestAttemptFragmentsDoNotChangeWire(t *testing.T) {
	ctx := withAttemptLog(logger.WithNewRequestCounter(t.Context()), "/v1/messages", nil)
	l := requestAttempts(ctx)
	var record attemptRecord
	l.emit = func(r attemptRecord) { record = r }
	req := httptest.NewRequestWithContext(ctx, "POST", "/v1/messages", nil)
	payload := strings.ReplaceAll(anthropicStream(startMessage, `{"input_tokens":0,"output_tokens":9}`), "\n", "\r\n")
	resp := sseRoundTripResponse(payload)
	l.begin(req, "anthropic")(resp, nil)
	var received strings.Builder
	for {
		var buf [1]byte
		n, err := resp.Body.Read(buf[:])
		received.Write(buf[:n])
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	_ = resp.Body.Close()
	if received.String() != payload || record.Usage["input_tokens"] != int64(0) || record.Usage["cache_read_input_tokens"] != int64(512) || record.StopReason != "end_turn" || record.ContentEvents != 1 || record.UsageState != "final" {
		t.Fatalf("record=%+v", record)
	}
}

func TestAttemptObserverIsOptIn(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		handler := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			if (requestAttempts(r.Context()) != nil) != enabled {
				t.Errorf("LogAttempts=%v", enabled)
			}
		})
		_ = captureStderrWithLevel(t, "info", func() {
			NewProxyMiddleware(handler, &Config{LogAttempts: enabled}).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/v1/models", nil))
		})
	}
}
