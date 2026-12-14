package core

import (
	"strings"
	"testing"
)

func TestRunFactsUseApprovalPolicy(t *testing.T) {
	for _, v := range []struct {
		auto, white, black, prompt bool
		want                       string
	}{
		{true, false, false, false, "approved automatically"},
		{true, false, true, false, "blacklisted calls denied, other calls approved automatically"},
		{true, true, false, true, "listed calls approved, other calls approved automatically"},
		{true, true, false, false, "listed calls approved, other calls denied"},
		{false, false, false, true, "require user approval"},
		{false, false, false, false, "other calls denied"},
	} {
		cfg := RequestOptions{ToolEnabled: true, ToolAutoApprove: v.auto}
		if v.white {
			cfg.ToolWhitelist = "rules"
		}
		if v.black {
			cfg.ToolBlacklist = "rules"
		}
		if got := RunFacts(cfg, v.prompt); !strings.Contains(got, v.want) {
			t.Errorf("got %s want %s", got, v.want)
		}
	}
}
