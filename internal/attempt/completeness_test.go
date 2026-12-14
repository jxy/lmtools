package attempt

import (
	"context"
	"testing"
	"time"
)

func TestCountsMustCoverTheReply(t *testing.T) {
	for _, tc := range []struct{ wire, body, want string }{
		{"messages", `{"usage":{"input_tokens":10}}`, "partial"},
		{"responses", `{"usage":{"output_tokens":4}}`, "partial"},
		{"chat", `{"usage":{"prompt_tokens":1,"completion_tokens":-1}}`, "partial"},
		{"messages", `{"usage":{"input_tokens":0,"output_tokens":0}}`, "final"},
		{"count_tokens", `{"input_tokens":0}`, "final"},
		{"embeddings", `{"usage":{"prompt_tokens":1}}`, "final"},
		{"responses", `{"usage":{}}`, "unknown"},
	} {
		a := attemptBody{ctx: context.Background(), record: Record{Started: time.Now(), Wire: tc.wire, Status: 200}, buffer: []byte(tc.body), emit: func(Record) {}}
		a.finish("")
		if a.record.UsageState != tc.want {
			t.Errorf("%s %s: got %s want %s", tc.wire, tc.body, a.record.UsageState, tc.want)
		}
	}
}

func TestMessageStartIsNotFinalOutput(t *testing.T) {
	for _, final := range []bool{false, true} {
		a := attemptBody{ctx: t.Context(), record: Record{Started: time.Now(), Wire: "messages", Status: 200, Stream: true}, emit: func(Record) {}}
		a.metadata([]byte(`{"message":{"usage":{"input_tokens":10,"output_tokens":1}}}`), "message_start", time.Now())
		delta := `{"delta":{"stop_reason":"end_turn"}}`
		if final {
			delta = `{"delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":0}}`
		}
		a.metadata([]byte(delta), "message_delta", time.Now())
		a.metadata([]byte(`{}`), "message_stop", time.Now())
		a.finish("")
		if (a.record.UsageState == "final") != final {
			t.Fatal(a.record)
		}
	}
}
