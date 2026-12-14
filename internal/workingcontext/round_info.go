package workingcontext

import (
	"lmtools/internal/core"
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
