package session

import (
	"bytes"
	"lmtools/internal/contextstate"
	"lmtools/internal/core"
	"strings"
	"testing"
)

func TestBranchCountsSharedCheckpointOnce(t *testing.T) {
	n := 3
	u := &core.Usage{InputTokens: &n, OutputTokens: &n}
	r := &contextstate.Receipt{Tag: "x", Prefix: "p", Maintenance: &core.Maintenance{Writer: core.TokenTotals{Attempts: 2, Input: 10}}}
	tree := Tree{Messages: map[string]Message{"1": {Role: core.RoleAssistant, Usage: u, Receipt: r}, "2": {Role: core.RoleAssistant, Parent: "1", Usage: u, Receipt: r}, "3": {Role: core.RoleAssistant, Parent: "1", Usage: u, Receipt: r}}, Children: map[string][]string{"1": {"2", "3"}}}
	for _, id := range []string{"2", "3"} {
		var b bytes.Buffer
		showBranchUsage(&b, tree, id)
		if !strings.Contains(b.String(), "(shared history): 4 attempts, input 16") {
			t.Fatal(b.String())
		}
	}
}

func TestWindowPersistsAndFiltersOnlyOldThinking(t *testing.T) {
	store := newStore(t)
	legacy := conversation(t, store)
	_, err := legacy.SaveReply(t.Context(), core.Response{Blocks: []core.Block{core.ReasoningBlock{Provider: "anthropic", Type: "thinking", Signature: "old"}, core.TextBlock{Text: "answer"}}}, "m")
	if err != nil {
		t.Fatal(err)
	}
	ask := func(at Ref, c Change) *Plan {
		p, err := store.Prepare(t.Context(), at, c, Turn{Prompt: "question"}, core.RequestOptions{ToolEnabled: true, Window: &core.PromptWindow{}, RunFacts: "[lmc] facts"}, PendingToolExecute)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	p := ask(legacy.Ref(), Change{})
	if p.window.Current.OmitThrough != legacy.Head {
		t.Fatal("legacy prefix not reset")
	}
	p.window.Current.System = "saved"
	s := commit(t, p)
	if _, err := s.SaveReply(t.Context(), core.Response{Blocks: []core.Block{core.ReasoningBlock{Provider: "anthropic", Type: "thinking", Signature: "new"}, core.TextBlock{Text: "answer"}}}, "m"); err != nil {
		t.Fatal(err)
	}
	p = ask(s.Ref(), Change{})
	var sig []string
	for _, msg := range p.Messages {
		for _, block := range msg.Blocks {
			if r, ok := block.(core.ReasoningBlock); ok {
				sig = append(sig, r.Signature)
			}
		}
	}
	if len(sig) != 1 || sig[0] != "new" || p.window.Current.System != "saved" {
		t.Fatalf("thinking %v system %s", sig, p.window.Current.System)
	}
	replacement := "replacement"
	if ask(s.Ref(), Change{System: &replacement}).window.Current.OmitThrough != s.Head {
		t.Fatal("explicit prompt retained old thinking")
	}
}

func TestRoundFeedbackAndBranchUsage(t *testing.T) {
	store := newStore(t)
	s := commit(t, prepare(t, store, Ref{}, Change{}, Turn{Prompt: "test"}))
	n := 10
	if _, err := s.SaveReply(t.Context(), core.Response{Text: "answer", Usage: &core.Usage{InputTokens: &n, OutputTokens: &n}}, "m"); err != nil {
		t.Fatal(err)
	}
	var listing bytes.Buffer
	if err := store.List(&listing); err != nil || strings.Contains(listing.String(), "Branch usage") {
		t.Fatal(err, listing.String())
	}
	if text := show(t, store, s.Ref(), ShowOptions{}); !strings.Contains(text, "Branch usage") {
		t.Fatal(text)
	}
	r := core.RoundInfo{Number: 2, Limit: 5, Context: 1234}
	stored, err := storeBlock(r.Block())
	if err != nil {
		t.Fatal(err)
	}
	block, err := loadBlock(stored)
	if err != nil || *block.(core.TextBlock).Round != r || block.(core.TextBlock).Text != "[lmc] round 2/5 | context ~1234" {
		t.Fatal(block, err)
	}
}
