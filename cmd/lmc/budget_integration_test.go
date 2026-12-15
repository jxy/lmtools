//go:build integration

package main

import (
	"strings"
	"testing"
)

func TestProcessBudgetSpansREPLTurns(t *testing.T) {
	m := newMatrix(t)
	m.usage = func(string) int { return 10 }
	out, diag, err := m.run("first\nsecond\nthird\n/exit\n", "-repl", "-no-stream", "-max-total-tokens", "30")
	if err == nil || m.requests() != 2 || !strings.Contains(out, "answer 2") || strings.Contains(out, "answer 3") || !strings.Contains(diag, "-max-total-tokens 30 reached") {
		t.Fatalf("%v, %d requests, %q, %q", err, m.requests(), out, diag)
	}
}

func TestUnpricedModelBeforeFirstRequest(t *testing.T) {
	m := newMatrix(t)
	file := writeTestAPIKeyFile(t, `{"Date":"2026-12-15","Models":{"other":{"Input":4,"Output":20,"Read":1,"Write5m":5,"Write1h":8}}}`)
	_, diag, err := m.run("hello", "-no-stream", "-prices", file, "-max-cost", "1")
	if err == nil || m.requests() != 0 || !strings.Contains(diag, "no -prices entry") {
		t.Fatal(err, m.requests(), diag)
	}
}
