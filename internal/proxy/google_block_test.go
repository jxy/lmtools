package proxy

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestGoogleBlocksAcrossWires(t *testing.T) {
	for name, body := range map[string]string{
		"prompt":     `{"promptFeedback":{"blockReason":"BLOCKLIST"}}`,
		"safety":     `{"candidates":[{"finishReason":"SAFETY"}]}`,
		"prohibited": `{"candidates":[{"finishReason":"PROHIBITED_CONTENT"}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			var reply GoogleResponse
			if err := json.Unmarshal([]byte(body), &reply); err != nil {
				t.Fatal(err)
			}
			msg := ConvertGoogleToAnthropic(&reply, "test")
			if msg.StopReason != "refusal" {
				t.Errorf("Messages stop = %q", msg.StopReason)
			}
			checkFilteredResponse(t, ConvertAnthropicResponseToOpenAIResponsesWithToolNameRegistry(msg, "test", nil))

			stream := "data: " + body + "\n\n"
			api := &Server{}
			w := newFlushableRecorder()
			anthropic, err := NewAnthropicStreamHandler(w, "test", t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if err := anthropic.SendMessageStart(); err != nil {
				t.Fatal(err)
			}
			if err := NewGoogleStreamParser(anthropic).Parse(strings.NewReader(stream)); err != nil || !strings.Contains(w.Body.String(), `"stop_reason":"refusal"`) {
				t.Errorf("Messages stream lost refusal: %v", err)
			}
			w = newFlushableRecorder()
			chat, err := NewOpenAIStreamWriter(w, "test", t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if err := api.convertGoogleStreamToOpenAI(t.Context(), strings.NewReader(stream), chat); err != nil || !strings.Contains(w.Body.String(), `"finish_reason":"content_filter"`) {
				t.Errorf("Chat stream lost filter: %v", err)
			}
			writer, _ := newTestResponsesStreamWriter(t)
			reason, err := api.convertGoogleStreamToResponses(t.Context(), strings.NewReader(stream), writer)
			if err != nil || reason != "content_filter" {
				t.Errorf("Responses stream finish = %q, err = %v", reason, err)
			}
		})
	}
}
