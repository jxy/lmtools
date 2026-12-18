package workingcontext

import (
	"lmtools/internal/contextstate"
	"lmtools/internal/core"
	"reflect"
	"strings"
	"testing"
)

func TestProjectedRoundLineReflectsOnlyNewWindow(t *testing.T) {
	raw := []core.TypedMessage{core.NewTextMessage("user", "question"), {Role: "assistant", Blocks: []core.Block{core.ToolUseBlock{ID: "1", Name: "read"}}}, {Role: "user", Blocks: []core.Block{core.ToolResultBlock{ToolUseID: "1", Content: "text"}, core.RoundInfo{Number: 4, Limit: 5, Context: 90000, Window: 100000, Ceiling: 87500}.Block()}}}
	cp := contextstate.Checkpoint{Count: 3, Continue: true, Handoff: "summary"}
	e := &Engine{}
	view := e.projection(raw, cp)
	blocks := view[len(view)-1].Blocks
	line := blocks[len(blocks)-1].(core.TextBlock)
	if line.Host != "round" || strings.Contains(line.Text, "90000") || !strings.Contains(line.Text, "handoff at 87500") || line.Round == nil || line.Round.Context == 90000 || !strings.Contains(line.Text, "round 4/5") {
		t.Fatal(line)
	}
	again := e.projection(append(raw, core.NewTextMessage("assistant", strings.Repeat("z", 999))), cp)
	if !reflect.DeepEqual(again[len(view)-1].Blocks[len(blocks)-1], line) {
		t.Fatal("later reply changed round line")
	}
}

func TestCarriedLegacyRoundPrefix(t *testing.T) {
	const stored = "[lmc] round 4 of 5 | context about 90000 of 100000 tokens | sent 600000"
	raw := []core.TypedMessage{
		core.NewTextMessage("user", "question"),
		{Role: "assistant", Blocks: []core.Block{core.ToolUseBlock{ID: "1", Name: "read"}}},
		{Role: "user", Blocks: []core.Block{core.ToolResultBlock{ToolUseID: "1", Content: "text"}, core.TextBlock{Host: "round", Text: stored}}},
	}
	cp := contextstate.Checkpoint{Count: len(raw), Continue: true, Handoff: "summary"}
	engine := Engine{ExtraTokens: 128}
	raw = append(raw, core.NewTextMessage("assistant", "later signed reply"))
	msgs := engine.projection(raw, cp)
	batch := msgs[len(msgs)-2]
	got := batch.Blocks[len(batch.Blocks)-1].(core.TextBlock)
	// The prior client persisted the pre-cut line but sent this projected one.
	const want = "[lmc] round 4 of 5 | context about 378 of 100000 tokens | sent 600000"
	if got.Text != want || raw[2].Blocks[1].(core.TextBlock).Text != stored {
		t.Fatalf("carried line = %q, want %q", got.Text, want)
	}
}

func TestJobNoticeKeepsTaskAcrossHandoff(t *testing.T) {
	question := core.NewTextMessage("user", "original request")
	call := core.TypedMessage{Role: "assistant", Blocks: []core.Block{core.ToolUseBlock{ID: "1", Name: "check"}}}
	batch := core.TypedMessage{Role: "user", Blocks: []core.Block{core.ToolResultBlock{ToolUseID: "1"}, core.RoundInfo{Number: 1, Limit: 4, Jobs: "job 1 running"}.Block()}}
	raw := []core.TypedMessage{
		question, call, batch, core.NewTextMessage("assistant", "early"),
		{Role: "user", Blocks: []core.Block{core.TextBlock{Host: "jobs", Text: "job 1 finished"}}},
	}
	end, mid := cutPoint(raw, 0, len(raw))
	if end != 3 || !mid {
		t.Fatalf("cut=%d mid=%v", end, mid)
	}
	engine := Engine{}
	view := engine.projection(raw, contextstate.Checkpoint{Count: end, Continue: mid})
	if !reflect.DeepEqual(view[1], question) || !reflect.DeepEqual(view[len(view)-1], raw[4]) {
		t.Fatal(view)
	}
	line := view[2].Blocks
	if !strings.Contains(line[len(line)-1].(core.TextBlock).Text, "job 1 running") {
		t.Fatal(line)
	}
	raw = append(raw, call, batch)
	view = engine.projection(raw, contextstate.Checkpoint{Count: len(raw), Continue: true})
	if !reflect.DeepEqual(view[1], question) {
		t.Fatal("job notice replaced the original request")
	}
}
