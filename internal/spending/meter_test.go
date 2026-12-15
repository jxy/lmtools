package spending

import (
	"encoding/json"
	"errors"
	"lmtools/internal/attempt"
	"lmtools/internal/core"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const fixture = `{"Date":"2026-12-15","Models":{"m":{"Input":4,"Read":1,"Write5m":5,"Write1h":8,"Output":20}}}`

func table(t *testing.T, data string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "prices.json")
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestCumulativeRates(t *testing.T) {
	m, err := New(210, "0.000760", table(t, fixture))
	if err != nil {
		t.Fatal(err)
	}
	if !errors.Is(m.Check("unlisted"), ErrStopped) || m.Check("m") != nil {
		t.Fatal("price validation")
	}
	bill := func(wire, usage string, split map[string]any) {
		t.Helper()
		rec := attempt.Record{Wire: wire, UsageState: "final", Usage: map[string]any{"cache_creation": split}}
		if !json.Valid([]byte(usage)) {
			t.Fatal("invalid test")
		}
		m.Record("m", rec, core.UsageFromPayload([]byte(usage)))
	}
	bill("count_tokens", `{}`, nil)
	bill("messages", `{"usage":{"input_tokens":20,"cache_read_input_tokens":50,"cache_creation_input_tokens":30,"output_tokens":5}}`, map[string]any{"ephemeral_5m_input_tokens": int64(20), "ephemeral_1h_input_tokens": int64(10)})
	if m.Remaining() != "budget left 105 tokens, $0.00035" {
		t.Fatal(m.Remaining())
	}
	bill("responses", `{"usage":{"input_tokens":100,"input_tokens_details":{"cached_tokens":50},"output_tokens":5,"output_tokens_details":{"reasoning_tokens":3}}}`, nil)
	if !errors.Is(m.Check("m"), ErrStopped) || !strings.Contains(m.Summary(), "$0.00076 of $0.00076") {
		t.Fatal(m.Summary())
	}
}

func TestUnknownStopsAndExplicitZeroWorks(t *testing.T) {
	m, err := New(10, "", "")
	if err != nil {
		t.Fatal(err)
	}
	m.Record("m", attempt.Record{UsageState: "final"}, core.UsageFromPayload([]byte(`{"usage":{"input_tokens":0,"output_tokens":0}}`)))
	if m.Check("m") != nil {
		t.Fatal(m.Summary())
	}
	m.Record("m", attempt.Record{UsageState: "partial"}, nil)
	if !errors.Is(m.Check("m"), ErrStopped) {
		t.Fatal("incomplete usage allowed")
	}
}

func TestInvalidBudget(t *testing.T) {
	path := table(t, fixture)
	for _, tc := range []struct {
		n           int64
		value, path string
	}{
		{-1, "", ""},
		{0, "1", ""},
		{0, "", path},
		{0, "0", path},
		{0, "-3", path},
		{0, "NaN", path},
		{0, "Inf", path},
		{0, "1", table(t, strings.Replace(fixture, `"Read":1,`, "", 1))},
		{0, "1", table(t, fixture+"{}")},
		{0, "1", table(t, strings.Replace(fixture, "2026-12-15", "bad", 1))},
	} {
		if _, err := New(tc.n, tc.value, tc.path); err == nil {
			t.Errorf("accepted %+v", tc)
		}
	}
}
