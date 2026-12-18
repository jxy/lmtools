package proxy

import (
	"io"
	"strings"
	"testing"
	"testing/iotest"
)

func TestConvertedRefusal(t *testing.T) {
	fromChat := ConvertOpenAIToAnthropic(&OpenAIResponse{Choices: []OpenAIChoice{{FinishReason: "content_filter"}}}, "model")
	if fromChat.StopReason != "refusal" {
		t.Errorf("Messages stop reason %q", fromChat.StopReason)
	}
	msg := &AnthropicResponse{StopReason: "refusal", Content: []AnthropicContentBlock{{Type: "text", Text: "partial"}, {Type: "tool_use", ID: "call", Name: "ping"}}}
	chat := ConvertAnthropicResponseToOpenAI(msg, "model")
	if chat.Choices[0].FinishReason != "content_filter" {
		t.Errorf("Chat finish reason %q", chat.Choices[0].FinishReason)
	}
	converted := ConvertAnthropicResponseToOpenAIResponsesWithToolNameRegistry(msg, "model", nil)
	checkFilteredResponse(t, converted)
	for _, item := range converted.Output {
		if item.Status == "completed" {
			t.Errorf("completed %s in a blocked response", item.Type)
		}
	}
	writer, rec := newTestResponsesStreamWriter(t)
	upstream := `data: {"type":"message_delta","delta":{"stop_reason":"refusal"}}

data: {"type":"message_stop"}

`
	// A read failure after message_stop cannot undo a completed decision.
	body := io.MultiReader(strings.NewReader(upstream), iotest.ErrReader(io.ErrUnexpectedEOF))
	reason, err := (&Server{}).convertAnthropicStreamToResponses(t.Context(), body, writer)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := writer.Finish(reason)
	if err != nil {
		t.Fatal(err)
	}
	checkFilteredResponse(t, resp)
	if !strings.Contains(rec.Body.String(), "response.incomplete") {
		t.Error("missing incomplete event")
	}
}

func checkFilteredResponse(t *testing.T, r *OpenAIResponsesResponse) {
	t.Helper()
	details, _ := r.IncompleteDetails.(map[string]any)
	if r.Status != "incomplete" || details["reason"] != "content_filter" {
		t.Errorf("response status %q, details %v", r.Status, r.IncompleteDetails)
	}
}
