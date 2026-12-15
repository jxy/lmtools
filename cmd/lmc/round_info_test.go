package main

import (
	"lmtools/internal/config"
	"lmtools/internal/core"
	"lmtools/internal/workingcontext"
	"strings"
	"testing"
)

func TestRoundFeedback(t *testing.T) {
	env := turnEnv{cfg: &config.Config{}}
	env.usage.sent = 1
	env.usage.task = core.TokenTotals{Input: 120, Attempts: 1, Read: 90}
	opts := core.RequestOptions{MaxToolRounds: 32}
	for _, mode := range []string{"full", "brief", "off"} {
		env.cfg.RoundInfo = mode
		results := []core.ToolResult{{ID: "r", Output: "[lmc] printed by command"}}
		line := env.roundLine(opts, 0, 30, core.Response{InputTokens: 1000}, results)
		if mode == "off" {
			if line != "" {
				t.Fatal(line)
			}
			continue
		}
		if !strings.Contains(line, "round 30 of 32") || !strings.Contains(line, "context about 10") || strings.Contains(line, "cached 90") != (mode == "full") {
			t.Fatal(line)
		}
		results[0].RoundLine = line
		blocks := core.ToolResultsMessageBlocks(results, "", nil)
		if len(blocks) != 2 || blocks[1].(core.TextBlock).Host != "round" {
			t.Fatal(blocks)
		}
		records := workingcontext.Records(core.TypedMessage{Role: "user", Blocks: blocks}, "ref", 0)
		if len(records) != 1 || !strings.Contains(records[0].Text, "printed by command") {
			t.Fatal(records)
		}
	}
}
