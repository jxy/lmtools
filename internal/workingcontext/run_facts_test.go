package workingcontext

import (
	"lmtools/internal/contextstate"
	"lmtools/internal/core"
	"reflect"
	"testing"
)

func TestHandoffRetainsRunFacts(t *testing.T) {
	fact := func(text string) core.TextBlock { return core.TextBlock{Host: "run", Text: text} }
	raw := []core.TypedMessage{
		{Role: "user", Blocks: []core.Block{core.TextBlock{Text: "first"}, fact("prior")}},
		core.NewTextMessage("assistant", "done"),
		core.NewTextMessage("user", "start another task"),
		{Role: "assistant", Blocks: []core.Block{core.ToolUseBlock{ID: "one", Name: "read"}}},
		{Role: "user", Blocks: []core.Block{core.ToolResultBlock{ToolUseID: "one", Content: "output"}, fact("current")}},
	}
	for _, tc := range []struct {
		end  int
		mid  bool
		want string
	}{{2, false, "prior"}, {5, true, "current"}} {
		cp := contextstate.Checkpoint{Count: tc.end, Continue: tc.mid, Handoff: "summary", Prefix: "p", Tag: "v"}
		w := &core.PromptWindow{}
		w.Bind("system", core.RequestOptions{RunFacts: "current"}, nil, false, "0005")
		e := Engine{WindowPrefix: w}
		got := e.projection(raw[:tc.end], cp)
		var facts []string
		for _, msg := range got {
			for _, block := range msg.Blocks {
				if f, ok := block.(core.TextBlock); ok && f.Host == "run" {
					facts = append(facts, f.Text)
				}
			}
		}
		if len(facts) != 1 || facts[0] != tc.want {
			t.Fatalf("boundary %d: got %q, want %s", tc.end, facts, tc.want)
		}
		w.Cut("p/v")
		w.Current.Facts = "later policy"
		again := e.projection(append(raw[:tc.end:tc.end], core.TypedMessage{Role: "user", Blocks: []core.Block{fact("later policy")}}), cp)
		if !reflect.DeepEqual(got, again[:len(got)]) {
			t.Fatalf("later settings rewrote the handoff: %+v", again)
		}
	}
}
