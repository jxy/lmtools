package attempt

import (
	"testing"
	"time"
)

func TestAttemptStreamTiming(t *testing.T) {
	start := time.Now()
	for _, tc := range []struct {
		name    string
		seconds []int
		last    int
	}{
		{"late", []int{1, 5, 8, 12}, 12}, {"early", []int{1, 5, 8}, 8}, {"silent", nil, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := attemptBody{limit: 1 << 20, record: Record{Started: start, Stream: true}}
			for _, sec := range tc.seconds {
				for _, part := range []string{"event: content_block_delta\r\ndata: {\"delta\":", " {\"text\":\"hi\"}}\r\n\r\n"} {
					a.feed([]byte(part), start.Add(time.Duration(sec)*time.Second))
				}
			}
			a.feed([]byte("event: ping\ndata: {\"type\":\"ping\"}\n\n:keepalive\n\n"), start.Add(14*time.Second))
			r := a.record
			if tc.last == 0 {
				if r.FirstContentNS != nil || r.LastContentNS != nil || r.MaxGapNS != nil || r.ContentEvents != 0 {
					t.Fatal(r)
				}
				return
			}
			if *r.FirstContentNS != int64(time.Second) || *r.LastContentNS != int64(tc.last)*int64(time.Second) || *r.MaxGapNS != int64(4*time.Second) {
				t.Fatal(r)
			}
		})
	}
}

func TestAttemptCountsToolStartWithoutArguments(t *testing.T) {
	for _, tc := range []struct{ wire, event string }{
		{"messages", `{"type":"content_block_start","content_block":{"type":"tool_use","name":"ping","input":{}}}`},
		{"responses", `{"type":"response.output_item.added","item":{"type":"function_call","name":"ping","arguments":""}}`},
	} {
		start := time.Now()
		a := attemptBody{record: Record{Started: start, Stream: true, Wire: tc.wire}}
		a.metadata([]byte(tc.event), "", start.Add(time.Second))
		a.metadata([]byte(`{"type":"ping"}`), "", start.Add(15*time.Second))
		if a.record.ContentEvents != 1 || a.record.LastContentNS == nil || *a.record.LastContentNS != int64(time.Second) {
			t.Fatalf("%s: %+v", tc.wire, a.record)
		}
	}
}

func TestSnapshotOnlyContentTiming(t *testing.T) {
	for _, tc := range []struct {
		payload string
		content bool
	}{
		{`{"type":"response.completed","response":{"output":[{"type":"message","content":[{"type":"output_text","text":"answer"}]}]}}`, true},
		{`{"type":"response.completed","response":{"output":[{"type":"function_call","name":"run","arguments":"{}"}]}}`, true},
		{`{"type":"response.output_item.done","item":{"type":"reasoning","summary":[{"type":"summary_text","text":"note"}]}}`, true},
		{`{"type":"response.output_text.done","text":"answer"}`, true},
		{`{"type":"response.completed","response":{"output":[],"usage":{"output_tokens":3}}}`, false},
		{`{"type":"response.completed","response":{"output":[{"type":"message","content":[{"type":"output_text","text":""}]}]}}`, false},
	} {
		start := time.Now()
		a := attemptBody{record: Record{Started: start, Wire: "responses", Stream: true}}
		a.metadata([]byte(tc.payload), "", start.Add(time.Second))
		if (a.record.FirstContentNS != nil) != tc.content {
			t.Errorf("unexpected timing for %s", tc.payload)
		}
		// A repeated snapshot must not make the stream appear active.
		a.metadata([]byte(tc.payload), "", start.Add(time.Minute))
		if tc.content && (a.record.ContentEvents != 1 || *a.record.LastContentNS != int64(time.Second)) {
			t.Errorf("repeated snapshot counted: %+v", a.record)
		}
	}
}
