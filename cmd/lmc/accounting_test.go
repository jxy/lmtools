package main

import (
	"bytes"
	"encoding/json"
	"io"
	"lmtools/internal/core"
	"lmtools/internal/ui"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestRunAccountsForRetriesAndMaintenance(t *testing.T) {
	var n atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch n.Add(1) {
		case 1:
			http.Error(w, "retry", http.StatusServiceUnavailable)
			return
		case 3:
			_, _ = io.WriteString(w, `{"content":[{"type":"text","text":"OK"}]}`)
			return
		}
		_, _ = io.WriteString(w, `{"type":"message","content":[{"type":"text","text":"ok"}],"usage":{"input_tokens":20,"output_tokens":2,"cache_read_input_tokens":10,"cache_creation_input_tokens":3}}`)
	}))
	defer server.Close()
	te := newTurnTestEnvAt(t, server.URL, "-provider", "anthropic", "-model", "claude-test", "-retries", "1")
	var out bytes.Buffer
	te.env.notifier = ui.NewNotifierWithWriter(&out)
	result, err := runTurn(t.Context(), te.env, te.opts, turnInput{text: "ask"})
	if err != nil {
		t.Fatal(err)
	}
	saved, err := result.Session.History()
	if err != nil {
		t.Fatal(err)
	}
	if saved.Messages[len(saved.Messages)-1].Usage == nil {
		t.Fatal("reply usage missing")
	}
	e := newContextWindow(te.env, te.opts)
	for range 2 {
		if _, err := e.Write(t.Context(), "write", "text"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := e.CountMessages(t.Context(), []core.TypedMessage{core.NewTextMessage("user", "text")}); err != nil {
		t.Fatal(err)
	}
	te.env.reportTotals()
	got := te.env.usage.total()
	cp := e.TakeMaintenance()
	if got.Attempts != int(n.Load()) || got.Attempts != 5 || got.Unknown != 2 || got.Input != 99 || cp == nil || cp.Writer.Attempts != 2 || cp.Sizing.Attempts != 1 || e.TakeMaintenance() != nil || !strings.Contains(out.String(), "Sizing tokens:") || !strings.Contains(out.String(), "Run total:") {
		t.Fatalf("%+v %+v %s", got, cp, out.String())
	}
}

func TestUsageCountsParsedToolFollowup(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reply := openAITextResponse("done")
		if calls.Add(1) == 1 {
			reply = toolCallResponse("echo", "ok")
		}
		reply["usage"] = map[string]int{"prompt_tokens": 13, "completion_tokens": 2}
		if err := json.NewEncoder(w).Encode(reply); err != nil {
			t.Error(err)
		}
	}))
	defer server.Close()
	te := newTurnTestEnvAt(t, server.URL, "-tool", "-tool-auto-approve")
	if _, err := runTurn(t.Context(), te.env, te.opts, turnInput{text: "ask"}); err != nil {
		t.Fatal(err)
	}
	if got := te.env.usage.total(); got.Attempts != 2 || got.Input != 26 || got.Output != 4 || got.Unknown != 0 {
		t.Fatal(got)
	}
}
