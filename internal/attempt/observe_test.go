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
