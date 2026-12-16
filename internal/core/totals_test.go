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
		{`{"usage":{"input_tokens":6330,"input_tokens_details":{"cached_tokens":0,"cache_write_tokens":6327},"output_tokens":8}}`, 6330, 0, 6327},
		{`{"response":{"usage":{"input_tokens":6389,"input_tokens_details":{"cached_tokens":6327,"cache_write_tokens":59},"output_tokens":8}}}`, 6389, 6327, 59},
		{`{"usage":{"prompt_tokens":4126,"prompt_tokens_details":{"cached_tokens":0,"cache_write_tokens":4123},"completion_tokens":8}}`, 4126, 0, 4123},
	} {
		var total TokenTotals
		total.Record(UsageFromPayload([]byte(tc.body)))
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
	total.Record(state.Usage())
	if total.Partial != 1 || total.Input != 10 {
		t.Fatalf("%+v", total)
	}
}

func TestResponsesWriteWithoutRead(t *testing.T) {
	u := UsageFromPayload([]byte(`{"usage":{"input_tokens":6190}}`))
	if u.CacheCreationInputTokens != nil {
		t.Fatal("invented a cache write count")
	}
	u = u.MergedWith(UsageFromPayload([]byte(`{"response":{"usage":{"input_tokens_details":{"cache_write_tokens":6144},"output_tokens":107}}}`)))
	var total TokenTotals
	total.Record(u)
	if total.Input != 6190 || total.Write != 6144 || u.CacheReadInputTokens != nil {
		t.Fatalf("usage %+v, totals %+v", u, total)
	}
	for _, body := range []string{
		`{"usage":{"input_tokens_details":{"cache_write_tokens":0}}}`,
		`{"usage":{"cache_creation_input_tokens":0,"input_tokens_details":{"cache_write_tokens":2}}}`,
	} {
		got := UsageFromPayload([]byte(body))
		if got == nil || got.CacheCreationInputTokens == nil || *got.CacheCreationInputTokens != 0 {
			t.Errorf("lost explicit zero in %s", body)
		}
	}
}
