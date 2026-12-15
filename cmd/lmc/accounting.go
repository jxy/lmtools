package main

import (
	"context"
	"lmtools/internal/core"
	"lmtools/internal/retry"
	"net/http"
	"time"
)

// Requests in a run are sequential. Count sends at the transport, then
// use the response parser's counts once. Discarded attempts stay unknown.
type runUsage struct {
	sent        int
	task        core.TokenTotals
	maintenance core.Maintenance
	started     time.Time
}

func (b *runUsage) observe(ctx context.Context) context.Context {
	return retry.WithAttemptObserver(ctx, func(*http.Request, string) func(*http.Response, error) {
		if b.started.IsZero() {
			b.started = time.Now()
		}
		b.sent++
		return nil
	})
}

type taskOutput struct {
	core.ResponseOutput
	book *runUsage
}

func (o taskOutput) HandleResponseComplete(r core.Response) {
	o.book.task.Record(r.Usage, r.CompletionError != nil || r.IncompleteReason != "")
	o.ResponseOutput.HandleResponseComplete(r)
}

func (b *runUsage) total() core.TokenTotals {
	t := b.task
	t.Add(b.maintenance.Writer)
	t.Add(b.maintenance.Sizing)
	t.Unknown += b.sent - t.Attempts
	t.Attempts = b.sent
	return t
}

func (env *turnEnv) reportTotals() {
	b := &env.usage
	if b.sent > 1 {
		env.notifier.Promptf("Run total: %s in %s\n", b.total(), time.Since(b.started).Round(time.Millisecond))
	}
}
