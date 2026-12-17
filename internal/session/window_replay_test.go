package session

import (
	"lmtools/internal/core"
	"testing"
)

func TestFullReplayLeavesCheckpointThinkingBehind(t *testing.T) {
	w := &core.PromptWindow{}
	cfg := core.RequestOptions{Window: w}
	past := core.PromptPrefix{System: "saved", Boundary: "checkpoint/tag"}
	w.Bind("full", cfg, &past, false, "0007")
	if w.Current.Boundary != "" || w.Current.OmitThrough != "0007" || !w.Changed {
		t.Fatal(w.Current)
	}
}

func TestThinkingCutoffUsesNumericMessageOrder(t *testing.T) {
	store := newStore(t)
	h := History{Messages: []Message{{ID: "ffff", Role: core.RoleAssistant}, {ID: "10000", Role: core.RoleAssistant}}}
	for _, sig := range []string{"before", "after"} {
		h.Contents = append(h.Contents, Content{Blocks: []core.Block{core.ReasoningBlock{Provider: "anthropic", Signature: sig}, core.TextBlock{Text: "answer"}}})
	}
	w := &core.PromptWindow{Ready: true}
	for i, cut := range []string{"ffff", "10000"} {
		w.Current.OmitThrough = cut
		v := store.view(h, "ses_test", Settings{}, core.RequestOptions{Window: w}, nil)
		if len(v.Messages[0].Blocks) != 1 || len(v.Messages[1].Blocks) != 2-i {
			t.Fatalf("cut %s: %+v", cut, v.Messages)
		}
	}
}

func TestResumedFactsSurviveCut(t *testing.T) {
	w := &core.PromptWindow{}
	w.Bind("system", core.RequestOptions{RunFacts: "changed"}, nil, false, "0007")
	w.Current.FactsAfter = "0007"
	w.Cut("prefix/tag")
	if w.Snapshot().FactsAfter != "0007" {
		t.Fatal(w.Current)
	}
}

func TestFactsOnResumeFollowLastVisibleMessage(t *testing.T) {
	store := newStore(t)
	sess := commit(t, prepare(t, store, Ref{}, Change{}, Turn{Prompt: "question"}))
	if _, err := sess.Append(t.Context(), Entry{Role: core.RoleSystem, Settings: &Settings{}}); err != nil {
		t.Fatal(err)
	}
	opts := core.RequestOptions{ToolEnabled: true, RunFacts: "run facts", Window: &core.PromptWindow{}}
	plan, err := sess.Prepare(t.Context(), Change{}, Turn{}, opts, PendingToolExecute)
	if err != nil {
		t.Fatal(err)
	}
	resumed := commit(t, plan)
	if _, err := resumed.SaveReply(t.Context(), core.Response{Text: "answer"}, "model"); err != nil {
		t.Fatal(err)
	}
	v, err := resumed.View(opts)
	if err != nil {
		t.Fatal(err)
	}
	user := v.Messages[len(v.Messages)-2]
	if len(user.Blocks) != 2 || user.Blocks[1] != (core.TextBlock{Host: "run", Text: "run facts"}) {
		t.Fatalf("resumed question: %+v", user)
	}
}

func TestInitialRunFactsPrecedeQuestionAndReplayOnce(t *testing.T) {
	store := newStore(t)
	opts := core.RequestOptions{ToolEnabled: true, RunFacts: "settings", Window: &core.PromptWindow{}}
	p, err := store.Prepare(t.Context(), Ref{}, Change{}, Turn{Prompt: "question"}, opts, PendingToolExecute)
	if err != nil {
		t.Fatal(err)
	}
	check := func(msg core.TypedMessage) {
		t.Helper()
		b := msg.Blocks
		if len(b) != 2 || b[0] != (core.TextBlock{Host: "run", Text: "settings"}) || b[1] != (core.TextBlock{Text: "question"}) {
			t.Fatalf("want settings then question, got %#v", b)
		}
	}
	check(p.Messages[len(p.Messages)-1])
	s := commit(t, p)
	if _, err := s.SaveReply(t.Context(), core.Response{Text: "answer"}, "model"); err != nil {
		t.Fatal(err)
	}
	opts.Window = &core.PromptWindow{}
	next, err := store.Prepare(t.Context(), s.Ref(), Change{}, Turn{Prompt: "next"}, opts, PendingToolExecute)
	if err != nil {
		t.Fatal(err)
	}
	check(next.Messages[len(next.Messages)-3])
	if b := next.Messages[len(next.Messages)-1].Blocks; len(b) != 1 || b[0] != (core.TextBlock{Text: "next"}) {
		t.Fatalf("repeated run settings on resume: %#v", b)
	}
}
