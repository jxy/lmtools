package workingcontext

import (
	"lmtools/internal/contextstate"
	"lmtools/internal/core"
	"strings"
	"testing"
)

func TestProjectedRoundLineReflectsOnlyNewWindow(t *testing.T) {
	raw := []core.TypedMessage{core.NewTextMessage("user", "question"), {Role: "assistant", Blocks: []core.Block{core.ToolUseBlock{ID: "1", Name: "read"}}}, {Role: "user", Blocks: []core.Block{core.ToolResultBlock{ToolUseID: "1", Content: "text"}, core.TextBlock{Host: "round", Text: "[lmc] round 4 of 5 | context about 90000 tokens | sent 600000"}}}}
	cp := contextstate.Checkpoint{Count: 3, Continue: true, Handoff: "summary"}
	e := &Engine{}
	view := e.projection(raw, cp)
	blocks := view[len(view)-1].Blocks
	line := blocks[len(blocks)-1].(core.TextBlock)
	if line.Host != "round" || strings.Contains(line.Text, "90000") || !strings.Contains(line.Text, "sent 600000") {
		t.Fatal(line)
	}
	again := e.projection(append(raw, core.NewTextMessage("assistant", strings.Repeat("z", 999))), cp)
	if again[len(view)-1].Blocks[len(blocks)-1] != line {
		t.Fatal("later reply changed round line")
	}
}
