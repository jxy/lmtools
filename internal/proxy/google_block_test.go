package proxy

import (
	"encoding/json"
	"lmtools/internal/core"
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
			checkGoogleMessagesStop(t, stream, "refusal")
			w := newFlushableRecorder()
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

func TestGoogleToolCompletion(t *testing.T) {
	const call = `{"candidates":[{"content":{"parts":[{"functionCall":{"name":"ping","args":{}}}]}}]}`
	var reply GoogleResponse
	if err := json.Unmarshal([]byte(call), &reply); err != nil {
		t.Fatal(err)
	}
	reply.Candidates[0].FinishReason = "STOP"
	msg := ConvertGoogleToAnthropic(&reply, "test")
	data, err := json.Marshal(msg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := core.ParseResponseProjection("anthropic", data); err != nil {
		t.Errorf("Messages client rejected call: %v", err)
	}
	if got := ConvertAnthropicResponseToOpenAI(msg, "test").Choices[0].FinishReason; got != "tool_calls" {
		t.Errorf("Chat finish = %q", got)
	}

	for reason, want := range map[string]string{"STOP": "tool_use", "SAFETY": "refusal", "MAX_TOKENS": "max_tokens"} {
		stream := "data: " + call + "\n\n" + `data: {"candidates":[{"finishReason":"` + reason + `"}]}` + "\n\n"
		checkGoogleMessagesStop(t, stream, want)
	}
}

func checkGoogleMessagesStop(t *testing.T, stream, want string) {
	t.Helper()
	w := newFlushableRecorder()
	handler, err := NewAnthropicStreamHandler(w, "test", t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := handler.SendMessageStart(); err != nil {
		t.Fatal(err)
	}
	if err := NewGoogleStreamParser(handler).Parse(strings.NewReader(stream)); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(w.Body.String(), `"stop_reason":"`+want+`"`) {
		t.Errorf("Messages stream did not finish with %q", want)
	}
}
