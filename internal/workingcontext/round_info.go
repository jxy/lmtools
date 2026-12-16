package workingcontext

import (
	"lmtools/internal/core"
	"slices"
	"strconv"
	"strings"
)

func RoundFeedback(opts core.RequestOptions, bodyBytes, round int, reply core.Response, results []core.ToolResult) core.RoundInfo {
	n := reply.InputTokens
	if n <= 0 {
		n = (bodyBytes + 1) / 2
	}
	batch := []core.TypedMessage{{Role: "assistant", Blocks: core.ReplyBlocks(reply)}, {Role: "user", Blocks: core.ToolResultsMessageBlocks(results, "", nil)}}
	info := core.RoundInfo{Number: round, Limit: opts.GetMaxToolRounds(), Context: addEstimatedTokens(n, estimate(batch, 0)), Window: opts.Context.Window}
	if opts.Context.Compacts() {
		info.Ceiling = opts.Context.Ceiling()
	}
	return info
}

// Only estimate through the carried batch. Later turns must leave
// the prefix intact, including for replies with signed thinking.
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
		if line.Round != nil {
			r := *line.Round
			r.Context = estimate(msgs[:batch+1], extra)
			line = r.Block()
		}
		m := &msgs[batch]
		m.Blocks = append(m.Blocks, line)
		if line.Round == nil {
			// Older clients saved the estimate before the cut, then sized the
			// projected prefix three times with the line itself included.
			const marker = " | context about "
			head, tail, ok := strings.Cut(line.Text, marker)
			if _, suffix, found := strings.Cut(tail, " "); ok && found {
				base := estimate(msgs[:batch], extra)
				for range 3 {
					n := addEstimatedTokens(base, size(*m))
					line.Text = head + marker + strconv.Itoa(n) + " " + suffix
					m.Blocks[len(m.Blocks)-1] = line
				}
			}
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
