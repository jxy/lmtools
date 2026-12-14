package workingcontext

import (
	"lmtools/internal/core"
	"slices"
	"strconv"
	"strings"
)

func RoundSize(r core.Response, results []core.ToolResult) int {
	return estimate([]core.TypedMessage{{Role: "assistant", Blocks: core.ReplyBlocks(r)}, {Role: "user", Blocks: core.ToolResultsMessageBlocks(results, "", nil)}}, 0)
}

// A carried batch is rendered again on each subsequent projection. Size
// the new line through that batch only so later replies never change it.
func restoreRoundLine(msgs, raw []core.TypedMessage, end, extra int) []core.TypedMessage {
	batch := len(msgs) - len(raw) + end - 1
	if batch < 0 || batch >= len(msgs) {
		return msgs
	}
	for _, b := range raw[end-1].Blocks {
		line, ok := b.(core.TextBlock)
		if !ok || line.Host != "round" {
			continue
		}
		before, tail, ok := strings.Cut(line.Text, " | context about ")
		if !ok {
			continue
		}
		_, suffix, ok := strings.Cut(tail, " ")
		if !ok {
			continue
		}
		m := &msgs[batch]
		m.Blocks = append(m.Blocks, line)
		for range 3 {
			line.Text = before + " | context about " + strconv.Itoa(estimate(msgs[:batch+1], extra)) + " " + suffix
			m.Blocks[len(m.Blocks)-1] = line
		}
		break
	}
	return msgs
}

// carryRunFacts restores the latest host settings at the handoff. A
// carried question may contain an earlier policy. Only edit the projection,
// since its blocks can still share storage with the saved conversation.
func carryRunFacts(projected, archive []core.TypedMessage) {
	var latest string
	for i := len(archive) - 1; i >= 0 && latest == ""; i-- {
		for _, block := range archive[i].Blocks {
			if line, ok := block.(core.TextBlock); ok && line.Host == "run" {
				latest = line.Text
			}
		}
	}
	if latest == "" {
		return
	}
	var handoff *core.TypedMessage
	for i := range projected {
		msg := &projected[i]
		if msg.Role != "user" {
			continue
		}
		if handoff == nil {
			handoff = msg
		}
		for j, b := range msg.Blocks {
			if line, ok := b.(core.TextBlock); ok && line.Host == "run" {
				if line.Text != latest {
					msg.Blocks = slices.Clone(msg.Blocks)
					line.Text = latest
					msg.Blocks[j] = line
				}
				return
			}
		}
	}
	if handoff != nil {
		handoff.Blocks = core.WithRunFacts(handoff.Blocks, latest)
	}
}
