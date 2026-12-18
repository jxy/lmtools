package core

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestIncompleteResponseCannotLeavePendingTools(t *testing.T) {
	partial := Response{
		Text: "Partial answer", IncompleteReason: "max_output_tokens",
		ToolCalls: []ToolCall{{ID: "call_1", Name: "universal_command", Args: json.RawMessage(`{"command":["echo"]}`)}},
		Blocks: []Block{
			ReasoningBlock{Type: "reasoning", Text: "Checking"},
			ToolUseBlock{ID: "call_1"},
			&ToolUseBlock{ID: "call_2"},
			TextBlock{Text: "Partial answer"},
		},
	}
	response := prepareResponseCompletion(RequestOptions{}, partial)
	if len(response.ToolCalls) != 0 || len(response.Blocks) != 2 || response.Text != partial.Text {
		t.Fatalf("unsafe or missing partial response: %+v", response)
	}
	if err := ValidateResponse(RequestOptions{}, response); err == nil || !strings.Contains(err.Error(), "partial answer") {
		t.Fatalf("incomplete response error = %v", err)
	}
	if len(partial.Blocks) != 4 {
		t.Fatal("completion handling mutated the source blocks")
	}
}

func TestCompletionDetectsBudgetWithoutMisclassifyingAnAnswer(t *testing.T) {
	count := 8
	for _, tt := range []struct {
		text string
		want string
	}{
		{"", "max_output_tokens"},
		{"done", ""},
	} {
		response := prepareResponseCompletion(RequestOptions{MaxTokens: count}, Response{
			Text: tt.text, Usage: &Usage{OutputTokens: &count},
			Blocks: []Block{ReasoningBlock{Type: "reasoning", Text: "Checking"}},
		})
		if response.IncompleteReason != tt.want {
			t.Errorf("text=%q: reason=%q, want %q", tt.text, response.IncompleteReason, tt.want)
		}
	}
}

func TestValidateResponseRejectsInvalidStructuredAnswers(t *testing.T) {
	schema := json.RawMessage(`{"type":"object","properties":{"answer":{"type":"integer","const":437}},"required":["answer"],"additionalProperties":false}`)
	for _, tt := range []struct {
		name     string
		cfg      RequestOptions
		response Response
		want     string
	}{
		{"valid object", RequestOptions{JSONMode: true}, Response{Text: `{"answer":437}`}, ""},
		{"fenced object", RequestOptions{JSONMode: true}, Response{Text: "```json\n{}\n```"}, "requested JSON"},
		{"array is not object", RequestOptions{JSONMode: true}, Response{Text: `[]`}, "not an object"},
		{"null is not object", RequestOptions{JSONMode: true}, Response{Text: `null`}, "not an object"},
		{"multiple JSON values", RequestOptions{JSONMode: true}, Response{Text: `{} {}`}, "requested JSON"},
		{"malformed JSON", RequestOptions{JSONMode: true}, Response{Text: `{"answer":`}, "requested JSON"},
		{"schema match", RequestOptions{JSONSchema: schema}, Response{Text: `{"answer":437}`}, ""},
		{"schema constraints left to provider", RequestOptions{JSONSchema: schema}, Response{Text: `{"answer":438}`}, ""},
		{"schema shape left to provider", RequestOptions{JSONSchema: schema}, Response{Text: `[]`}, ""},
		{"schema invalid JSON", RequestOptions{JSONSchema: schema}, Response{Text: "```json\n{}\n```"}, "requested JSON"},
		{"huge positive exponent", RequestOptions{JSONSchema: schema}, Response{Text: `{"answer":1e2147483648}`}, ""},
		{"huge negative exponent", RequestOptions{JSONSchema: schema}, Response{Text: `{"answer":1e-2147483648}`}, ""},
		{"tool intermediate", RequestOptions{JSONMode: true}, Response{ToolCalls: []ToolCall{{ID: "call_1"}}}, ""},
		{"thinking only", RequestOptions{}, Response{Blocks: []Block{ReasoningBlock{Type: "reasoning", Text: "Checking"}}}, "without an answer"},
		{"interrupted stream", RequestOptions{}, Response{Text: "partial", IncompleteReason: "stream_interrupted"}, "stream ended"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			err := ValidateResponse(tt.cfg, tt.response)
			if tt.want == "" {
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error=%v, want %q", err, tt.want)
			}
		})
	}
}

func TestProviderBlockDiagnostics(t *testing.T) {
	const refusal = `"stop_reason":"refusal","stop_details":{"type":"refusal","category":"reasoning_extraction","explanation":"not for display"}`
	const prompt = `{"promptFeedback":{"blockReason":"SAFETY","safetyRatings":[{"category":"ignored"},{"category":"HARM_CATEGORY_HARASSMENT","blocked":true}]}}`
	const parts = `"content":{"parts":[{"text":"partial"},{"functionCall":{"name":"unapproved","args":{}}}]}`
	sse := func(events ...string) string {
		return "data: " + strings.Join(events, "\n\ndata: ") + "\n\n"
	}
	for _, tc := range []struct{ name, provider, body, stream, category, text string }{
		{
			"messages", "anthropic", `{"content":[],` + refusal + `}`,
			sse(`{"type":"message_start","message":{"content":[]}}`,
				`{"type":"message_delta","delta":{`+refusal+`}}`,
				`{"type":"message_stop"}`),
			"reasoning_extraction", "",
		},
		{"prompt", "google", prompt, sse(prompt), "HARM_CATEGORY_HARASSMENT", ""},
		{
			"candidate", "google", `{"candidates":[{"finishReason":"PROHIBITED_CONTENT",` + parts + `}]}`,
			sse(`{"candidates":[{`+parts+`}]}`,
				`{"candidates":[{"finishReason":"PROHIBITED_CONTENT"}]}`,
				`{"usageMetadata":{"totalTokenCount":12}}`),
			"PROHIBITED_CONTENT", "partial",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, stream := range []bool{false, true} {
				body := tc.body
				if stream {
					body = tc.stream
				}
				cfg := RequestOptions{Provider: tc.provider, Model: "test", StreamChat: stream}
				raw := &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}
				res, err := HandleResponseWithOptions(t.Context(), cfg, raw, &MockLogger{}, nil,
					ResponseParseOptions{Output: &recordingResponseOutput{}})
				if err != nil {
					t.Errorf("stream=%t: %v", stream, err)
					continue
				}
				err = ValidateResponse(cfg, res)
				if err == nil || !strings.Contains(err.Error(), tc.category) || strings.Contains(err.Error(), "not for display") {
					t.Errorf("stream=%t: unexpected diagnostic %v", stream, err)
				}
				if res.Text != tc.text || len(res.ToolCalls) != 0 || len(res.Blocks) > 1 {
					t.Errorf("stream=%t: %+v, %v", stream, res, err)
				}
			}
		})
	}
}

func TestGoogleIncompleteTools(t *testing.T) {
	const call = `data: {"candidates":[{"content":{"parts":[{"text":"partial"},{"functionCall":{"name":"ping","args":{}}}]}}]}` + "\n\n"
	const stop = `data: {"candidates":[{"finishReason":"STOP"}]}` + "\n\n"
	for _, tc := range []struct{ end, want string }{
		{"", "stream_interrupted"},
		{"data: {broken\n\n" + stop, "invalid_stream"},
		{`data: {"candidates":[{"finishReason":"MAX_TOKENS"}]}` + "\n\n", "max_output_tokens"},
		{stop, ""},
	} {
		cfg := RequestOptions{Provider: "google", Model: "test", StreamChat: true}
		raw := &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(call + tc.end))}
		resp, err := HandleResponseWithOptions(t.Context(), cfg, raw, &MockLogger{}, nil, ResponseParseOptions{Output: &recordingResponseOutput{}})
		if err != nil || resp.IncompleteReason != tc.want || resp.Text != "partial" || (len(resp.ToolCalls) == 1) != (tc.want == "") || (ValidateResponse(cfg, resp) == nil) != (tc.want == "") {
			t.Errorf("expected reason %q, got %+v, err %v", tc.want, resp, err)
		}
	}
}
