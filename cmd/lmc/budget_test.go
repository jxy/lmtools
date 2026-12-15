package main

import (
	"encoding/json"
	"errors"
	"io"
	"lmtools/internal/core"
	"lmtools/internal/spending"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestBudgetStopsRetriesAndMaintenance(t *testing.T) {
	for _, status := range []int{200, 503} {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_, _ = io.WriteString(w, `{"content":[{"type":"text","text":"draft"}],"usage":{"input_tokens":5,"output_tokens":5}}`)
		}))
		te := newTurnTestEnvAt(t, srv.URL, "-provider", "anthropic", "-model", "claude-test", "-retries", "2", "-max-total-tokens", "10")
		e := newContextWindow(te.env, te.opts)
		if _, err := e.Write(t.Context(), "write", "input"); status == 200 && err != nil {
			t.Fatal(err)
		}
		if _, err := e.CountText(t.Context(), "too late"); !errors.Is(err, spending.ErrStopped) {
			t.Fatal(err)
		}
		if _, err := runTurn(t.Context(), te.env, te.opts, turnInput{text: "ask"}); !errors.Is(err, spending.ErrStopped) {
			t.Fatal(err)
		}
		srv.Close()
		if calls.Load() != 1 || te.env.usage.total().Attempts != 1 {
			t.Fatal(calls.Load(), te.env.usage.total())
		}
	}
}

func TestBudgetSavesCallsBeforeExecutionAndResume(t *testing.T) {
	path := filepath.Join(t.TempDir(), "called")
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if n.Add(1) == 1 {
			answer := toolCallResponse("sh", "-c", `echo once >> "$1"`, "sh", path)
			answer["usage"] = map[string]int{"prompt_tokens": 40, "completion_tokens": 10}
			writeBudgetJSON(t, w, answer)
			return
		}
		writeBudgetJSON(t, w, openAITextResponse("done"))
	}))
	defer srv.Close()
	te := newTurnTestEnvAt(t, srv.URL, "-tool", "-tool-auto-approve", "-max-total-tokens", "49")
	out, err := runTurn(t.Context(), te.env, te.opts, turnInput{text: "start"})
	if !errors.Is(err, spending.ErrStopped) || out.Session == nil || !strings.Contains(err.Error(), "-resume "+out.Session.Ref().String()) {
		t.Fatal(out, err)
	}
	if _, err = os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("tool ran after exhaustion", err)
	}
	te.env.cfg.Budget = nil
	te.env.cfg.Start = out.Session.Ref()
	if _, err = runTurn(t.Context(), te.env, te.opts, turnInput{}); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "once\n" || n.Load() != 2 {
		t.Fatal(err, string(data), n.Load())
	}
}

func TestCostBudgetReportsRemainderAndPreservesFinalAnswer(t *testing.T) {
	prices := filepath.Join(t.TempDir(), "prices")
	if err := os.WriteFile(prices, []byte(`{"Date":"2026-12-15","Models":{"gpt-test":{"Input":1,"Read":0.5,"Write5m":0,"Write1h":0,"Output":2}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		a := openAITextResponse("finished")
		if n.Add(1) == 1 {
			a = toolCallResponse("echo", "hi")
		} else if !strings.Contains(string(data), "budget left $0.00001") {
			t.Errorf("budget line missing: %s", data)
		}
		a["usage"] = map[string]int{"prompt_tokens": 10, "completion_tokens": 5}
		writeBudgetJSON(t, w, a)
	}))
	defer srv.Close()
	te := newTurnTestEnvAt(t, srv.URL, "-tool", "-tool-auto-approve", "-max-cost", "0.00003", "-prices", prices)
	out, err := runTurn(t.Context(), te.env, te.opts, turnInput{text: "test"})
	if err != nil || out.Session == nil || n.Load() != 2 {
		t.Fatal(err, out, n.Load())
	}
	ref := out.Session.Ref()
	h, err := te.env.store.History(ref)
	if err != nil || h.Contents[len(h.Contents)-1].Blocks[0].(core.TextBlock).Text != "finished" {
		t.Fatal(err)
	}
	if !strings.Contains(te.env.cfg.Budget.Summary(), "$0.00004 of $0.00003") {
		t.Fatal(te.env.cfg.Budget.Summary())
	}
	if _, err = runTurn(t.Context(), te.env, te.opts, turnInput{text: "next", from: out.Session}); !errors.Is(err, spending.ErrStopped) || n.Load() != 2 {
		t.Fatal(n.Load(), err)
	}
}

func writeBudgetJSON(t *testing.T, w http.ResponseWriter, v any) {
	t.Helper()
	if err := json.NewEncoder(w).Encode(v); err != nil {
		t.Error(err)
	}
}
