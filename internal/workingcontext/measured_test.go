package workingcontext

import (
	"context"
	"errors"
	"lmtools/internal/contextcfg"
	"lmtools/internal/contextstate"
	"lmtools/internal/core"
	"strings"
	"testing"
)

// measuredHistory is a finished exchange whose question is long by the
// estimate, then a new question. The reply's receipt says the provider
// counted its request, the first message alone, as tokens.
func measuredHistory(e *Engine, tokens int) ([]core.TypedMessage, []contextstate.Ref) {
	raw := []core.TypedMessage{
		core.NewTextMessage("user", strings.Repeat("plain words ", 300)),
		core.NewTextMessage("assistant", "noted"),
		core.NewTextMessage("user", "next question"),
	}
	refs := MemoryRefs(raw)
	refs[1].Receipt = &contextstate.Receipt{RequestDigest: e.requestDigest(raw[:1]), RequestCount: 1, InputTokens: tokens}
	return raw, refs
}

// The trigger sizes a request that extends a counted one as the count plus
// an estimate of the messages added since.
func TestTriggerUsesTheProvidersCountOfThePreviousRequest(t *testing.T) {
	ctx := context.Background()
	e := testEngine(contextcfg.Handoff)
	writes := 0
	e.Write = func(context.Context, string, string) (string, error) { writes++; return "HANDOFF", nil }
	raw, refs := measuredHistory(e, 300)
	if est := estimate(raw, e.ExtraTokens); est < e.Binding.CutThreshold() {
		t.Fatalf("estimate %d is under the trigger %d; the test needs a longer question", est, e.Binding.CutThreshold())
	}
	e.measured = measuredReceipt(refs)
	size, measured := e.inputSize(raw)
	if !measured || size != 300+estimate(raw[1:], 0) {
		t.Fatalf("size = %d measured %t, want the count plus the added messages", size, measured)
	}
	if _, err := e.Project(ctx, raw, refs, MemoryTranscript(refs), false); err != nil || writes != 0 || e.current.Count != 0 {
		t.Fatalf("a request counted under the trigger was cut: writes %d count %d %v", writes, e.current.Count, err)
	}
	if r := e.Receipt(); r.RequestCount != len(raw) || r.RequestDigest != e.requestDigest(raw) {
		t.Fatalf("receipt = %+v, want the request just projected", r)
	}
}

// A count applies only to a request the new one starts with: another model
// or schema, or a changed earlier message, falls back to the estimate.
func TestTriggerIgnoresACountOfADifferentRequest(t *testing.T) {
	for name, change := range map[string]func(e *Engine, raw []core.TypedMessage, refs []contextstate.Ref){
		"sizing": func(e *Engine, _ []core.TypedMessage, _ []contextstate.Ref) { e.Sizing = "another model" },
		"schema": func(e *Engine, _ []core.TypedMessage, _ []contextstate.Ref) { e.ExtraTokens += 10 },
		"prefix": func(_ *Engine, raw []core.TypedMessage, _ []contextstate.Ref) {
			raw[0] = core.NewTextMessage("user", strings.Repeat("other words ", 300))
		},
		"count": func(_ *Engine, _ []core.TypedMessage, refs []contextstate.Ref) { refs[1].Receipt.RequestCount = 2 },
	} {
		t.Run(name, func(t *testing.T) {
			e := testEngine(contextcfg.Handoff)
			writes := 0
			e.Write = func(context.Context, string, string) (string, error) { writes++; return "HANDOFF", nil }
			raw, refs := measuredHistory(e, 300)
			change(e, raw, refs)
			e.measured = measuredReceipt(refs)
			if _, measured := e.inputSize(raw); measured {
				t.Fatal("sized from a count of a different request")
			}
			if _, err := e.Project(context.Background(), raw, refs, MemoryTranscript(refs), false); err != nil || writes == 0 {
				t.Fatalf("the estimate over the trigger did not cut: writes %d %v", writes, err)
			}
		})
	}
}

// Admission takes the same size: a count under the ceiling admits a request
// the estimate puts over it without a measuring request, and a count over the
// ceiling refuses one the estimate would admit.
func TestAdmissionUsesTheProvidersCount(t *testing.T) {
	ctx := context.Background()
	e := testEngine(contextcfg.Handoff)
	e.Binding.Window = 2048
	e.CountMessages = func(context.Context, []core.TypedMessage) (int, error) {
		t.Fatal("measured a request the provider already counted")
		return 0, nil
	}
	e.CountText = func(context.Context, string) (int, error) {
		t.Fatal("measured text of a request the provider already counted")
		return 0, nil
	}
	raw, refs := measuredHistory(e, 900)
	raw[0] = core.NewTextMessage("user", strings.Repeat("plain words ", 400))
	refs[1].Receipt.RequestDigest = e.requestDigest(raw[:1])
	if est := estimate(raw, e.ExtraTokens); est <= e.Binding.Ceiling() {
		t.Fatalf("estimate %d is under the ceiling %d; the test needs a longer question", est, e.Binding.Ceiling())
	}
	e.measured = measuredReceipt(refs)
	if err := e.admit(ctx, raw, false); err != nil {
		t.Fatalf("a request counted under the ceiling was refused: %v", err)
	}

	small := []core.TypedMessage{core.NewTextMessage("user", "short"), core.NewTextMessage("assistant", "ok"), core.NewTextMessage("user", "again")}
	e.measured = &contextstate.Receipt{RequestDigest: e.requestDigest(small[:1]), RequestCount: 1, InputTokens: 5000}
	err := e.admit(ctx, small, false)
	var over budgetExceeded
	if !errors.As(err, &over) || !strings.Contains(err.Error(), "request measured at") {
		t.Fatalf("a request counted over the ceiling: %v", err)
	}
}
