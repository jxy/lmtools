package session

import (
	"fmt"
	"io"
	"lmtools/internal/core"
)

func showBranchUsage(w io.Writer, tree Tree, id string) {
	var total core.TokenTotals
	seen := map[string]bool{}
	hasUsage, shared := false, false
	for id != "" {
		m, ok := tree.Messages[id]
		if !ok {
			break
		}
		if len(tree.Children[id]) > 1 {
			shared = true
		}
		if m.Role == core.RoleAssistant {
			total.Record(m.Usage, m.Incomplete, 0)
			hasUsage = hasUsage || m.Usage != nil
		}
		if r := m.Receipt; r != nil && r.Maintenance != nil {
			key := r.Prefix + "/" + r.Tag
			if !seen[key] {
				seen[key] = true
				total.Add(r.Maintenance.Writer)
				total.Add(r.Maintenance.Sizing)
				hasUsage = true
			}
		}
		id = m.Parent
	}
	if !hasUsage {
		return
	}
	label := ""
	if shared {
		label = " (shared history)"
	}
	fmt.Fprintf(w, "  Branch usage%s: %s\n", label, total)
}
