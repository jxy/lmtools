package main

import (
	"encoding/json"
	"io"
	"lmtools/internal/core"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestBindingRetryIsScopedAndKeepsInput(t *testing.T) {
	var n atomic.Int32
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		i := n.Add(1)
		if i == 2 && (strings.Contains(string(raw), "thinking") || !strings.Contains(string(raw), "9007199254740993")) {
			t.Error(string(raw))
		}
		http.Error(w, "thinking bound to a different conversation", 400)
	}))
	defer s.Close()
	te := newTurnTestEnvAt(t, s.URL)
	body := `{"messages":[{"role":"assistant","content":[{"type":"thinking","signature":"abc"},{"type":"tool_use","input":{"x":9007199254740993}}]}]}`
	req, _ := http.NewRequest("POST", s.URL+"/v1/messages", strings.NewReader(body))
	w := &core.PromptWindow{Head: "2"}
	resp, err := te.env.sendTask(t.Context(), newRetryClient(t.Context(), te.env.cfg), req, []byte(body), w, "claude-test")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if !w.Recovered || w.Current.OmitThrough != "2" || n.Load() != 2 {
		t.Fatal(w, n.Load())
	}
}

func TestStablePrefixResume(t *testing.T) {
	var old core.PromptPrefix
	cfg := core.RequestOptions{ToolEnabled: true}
	raw, _ := json.Marshal(core.PromptPrefix{System: "previous", Tools: core.AdvertisedTools(cfg)})
	if err := json.Unmarshal(raw, &old); err != nil {
		t.Fatal(err)
	}
	w := &core.PromptWindow{}
	w.Bind("current", cfg, &old, false, "5")
	if w.Current.System != "previous" {
		t.Fatal(w)
	}
	w.Cut("new")
	if w.Current.System != "current" || w.Current.OmitThrough != "5" {
		t.Fatal(w)
	}
}
