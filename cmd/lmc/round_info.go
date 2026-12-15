package main

import (
	"fmt"
	"lmtools/internal/core"
	"lmtools/internal/workingcontext"
	"time"
)

func (env *turnEnv) roundLine(opts core.RequestOptions, bodyBytes, round int, reply core.Response, results []core.ToolResult) string {
	if env.cfg.RoundInfo == "off" {
		return ""
	}
	n := reply.InputTokens
	if n <= 0 {
		n = (bodyBytes + 1) / 2
	}
	n += workingcontext.RoundSize(reply, results)
	book := &env.usage
	book.mu.Lock()
	defer book.mu.Unlock()
	totals := book.total()
	var extra string
	if env.cfg.RoundInfo != "brief" {
		if totals.Attempts > 0 {
			extra = fmt.Sprintf(" | sent %d (cached %d), received %d", totals.Input, totals.Read, totals.Output)
			if totals.Unknown+totals.Partial > 0 {
				extra += " (incomplete totals)"
			}
		}
		if !book.started.IsZero() {
			extra += fmt.Sprintf(" | elapsed %s", time.Since(book.started).Round(time.Second))
		}
	}
	if env.cfg.Budget != nil {
		extra += " | " + env.cfg.Budget.Remaining()
	}
	window := ""
	if opts.Context.Window > 0 {
		window = fmt.Sprintf(" of %d", opts.Context.Window)
		if opts.Context.Compacts() {
			window += fmt.Sprintf(", handoff ceiling %d", opts.Context.Ceiling())
		}
	}
	return fmt.Sprintf("[lmc] round %d of %d | context about %d%s tokens%s", round, opts.GetMaxToolRounds(), n, window, extra)
}
