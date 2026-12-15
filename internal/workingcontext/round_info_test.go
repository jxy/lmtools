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
