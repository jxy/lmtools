package workingcontext

import (
	"context"
	"encoding/json"
	"lmtools/internal/contextcfg"
	"lmtools/internal/core"
	"strings"
	"testing"
)

func TestPhaseReceiptBoundToCurrentBatch(t *testing.T) {
	for _, accepted := range []bool{true, false} {
		e := testEngine(contextcfg.Handoff)
		e.Binding.Early = true
		e.Binding.Window = 32768
		e.Binding.Trigger = 3000
		e.History.phaseHints = true
		writes := 0
		e.Write = func(context.Context, string, string) (string, error) { writes++; return "milestone", nil }
		question := "short"
		if accepted {
			question = strings.Repeat("q", 2300)
		}
		raw := []core.TypedMessage{core.NewTextMessage("user", question)}
		e.BindMemory(raw, MemoryRefs(raw))
		decision, err := e.History.CallTool(t.Context(), "request_compaction", json.RawMessage("{}"))
		if err != nil {
			t.Fatal(err)
		}
		d := decision.(phaseDecision)
		if d.Accepted != accepted || d.Minimum != 1000 || (d.Progress >= d.Minimum) != accepted {
			t.Fatal(d)
		}
		raw = append(raw, core.TypedMessage{Role: "assistant", Blocks: []core.Block{
			core.ReasoningBlock{Provider: "anthropic", Signature: "prior-sig"},
			core.ToolUseBlock{ID: "h", Name: "mcp__history__request_compaction"},
			core.ToolUseBlock{ID: "w", Name: "read"},
		}}, core.TypedMessage{Role: "user", Blocks: []core.Block{
			core.ToolResultBlock{ToolUseID: "h", Handoff: d.Accepted},
			core.ToolResultBlock{ToolUseID: "w", Content: "FRESH " + strings.Repeat("z", 2200)},
		}})
		project := func() []core.TypedMessage {
			refs := MemoryRefs(raw)
			v, err := e.Project(t.Context(), raw, refs, MemoryTranscript(refs), false)
			if err != nil {
				t.Fatal(err)
			}
			return v
		}
		v := project()
		if accepted {
			b, _ := json.Marshal(v)
			if !e.current.Continue || writes != 1 || !strings.Contains(string(b), "FRESH") || strings.Contains(string(b), "prior-sig") {
				t.Fatal(writes, string(b))
			}
		} else if writes != 0 {
			t.Fatal("parallel output made a rejected request eligible")
		}
		raw = append(raw, core.NewTextMessage("assistant", "done"), core.NewTextMessage("user", "more"))
		project()
		if accepted && writes != 1 || !accepted && writes != 0 {
			t.Fatal("old request fired later", writes)
		}
	}
}
