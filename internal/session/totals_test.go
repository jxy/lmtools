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
