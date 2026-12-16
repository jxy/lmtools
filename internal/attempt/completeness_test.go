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

func TestErrorMetadataKeepsCountsOnly(t *testing.T) {
	const failure = `{"model":"private","usage":{"input_tokens":9}}`
	for _, tc := range []struct {
		status int
		event  string
	}{{401, ""}, {200, "error"}, {200, "response.failed"}} {
		a := attemptBody{record: Record{Status: tc.status}}
		a.metadata([]byte(failure), tc.event, time.Now())
		if a.record.ServedModel != "" || a.record.Usage["input_tokens"] != int64(9) {
			t.Fatal(tc, a.record)
		}
	}
	a := attemptBody{record: Record{Status: 200}}
	a.metadata([]byte(`{"model":"verified","error":null}`), "", time.Now())
	if a.record.ServedModel != "verified" {
		t.Fatal("lost successful model identity")
	}
}

func TestResponsesCacheWritesInAttempts(t *testing.T) {
	a := attemptBody{record: Record{Status: 200, Wire: "responses", Stream: true}}
	a.metadata([]byte(`{"response":{"usage":{"input_tokens":6190,"output_tokens":107,"input_tokens_details":{"cached_tokens":0,"cache_write_tokens":6144,"unrelated":123}}}}`), "response.completed", time.Now())
	details, _ := a.record.Usage["input_tokens_details"].(map[string]any)
	if len(details) != 2 || details["cache_write_tokens"] != int64(6144) || details["cached_tokens"] != int64(0) {
		t.Fatal(a.record.Usage)
	}
}
