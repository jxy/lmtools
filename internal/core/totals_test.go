package core

import "testing"

func TestTotalsRespectCacheScope(t *testing.T) {
	for _, tc := range []struct {
		body               string
		input, read, write int64
	}{
		{`{"usageMetadata":{"promptTokenCount":45,"cachedContentTokenCount":30,"candidatesTokenCount":8}}`, 45, 30, 0},
		{`{"usage":{"input_tokens":10,"output_tokens":8,"cache_read_input_tokens":12,"cache_creation":{"ephemeral_5m_input_tokens":5,"ephemeral_1h_input_tokens":18}}}`, 45, 12, 23},
		{`{"usage":{"input_tokens":45,"input_tokens_details":{"cached_tokens":30},"output_tokens":8}}`, 45, 30, 0},
	} {
		var total TokenTotals
		total.Record(UsageFromPayload([]byte(tc.body)), false, 0)
		if total.Input != tc.input || total.Read != tc.read || total.Write != tc.write || total.Output != 8 || total.Partial != 0 {
			t.Errorf("%s: %+v", tc.body, total)
		}
	}
}

func TestStoredStreamUsageNeedsFinalOutput(t *testing.T) {
	state := new(AnthropicStreamState)
	for _, s := range []string{`data: {"type":"message_start","message":{"usage":{"input_tokens":10,"output_tokens":1}}}`, `data: {"type":"message_delta","delta":{"stop_reason":"end_turn"}}`, `data: {"type":"message_stop"}`} {
		if _, _, _, err := state.ParseLine(s); err != nil {
			t.Fatal(err)
		}
	}
	var total TokenTotals
	total.Record(state.Usage(), false, 0)
	if total.Partial != 1 || total.Input != 10 {
		t.Fatalf("%+v", total)
	}
}
