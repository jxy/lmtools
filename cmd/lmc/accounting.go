package main

import (
	"context"
	"encoding/json"
	"fmt"
	"lmtools/internal/attempt"
	"lmtools/internal/constants"
	"lmtools/internal/core"
	"lmtools/internal/logger"
	"lmtools/internal/retry"
	"net/http"
	"strings"
	"sync"
	"time"
)

type runUsage struct {
	mu          sync.Mutex
	task        core.TokenTotals
	maintenance core.Maintenance
	started     time.Time
}

func (env *turnEnv) observe(ctx context.Context, purpose, model string, pending *core.Maintenance) context.Context {
	if env.cfg.Budget != nil {
		ctx = retry.WithSendGuard(ctx, func() error { return env.cfg.Budget.Check(model) })
	}
	return retry.WithAttemptObserver(ctx, func(req *http.Request, _ string) func(*http.Response, error) {
		book := &env.usage
		book.mu.Lock()
		if book.started.IsZero() {
			book.started = time.Now()
		}
		book.mu.Unlock()
		return attempt.Observe(req, attempt.Record{}, constants.DefaultMaxResponseBodySize, func(rec attempt.Record) {
			data, _ := json.Marshal(map[string]any{"usage": rec.Usage})
			if rec.Wire == "google" {
				data, _ = json.Marshal(map[string]any{"usageMetadata": rec.Usage})
			}
			u := core.UsageFromPayload(data)
			env.cfg.Budget.Record(model, rec, u)
			var one core.TokenTotals
			if rec.Wire == "count_tokens" {
				// This measures the size of a future input. It is not a generation.
				one.Attempts, one.Elapsed = 1, time.Duration(rec.DurationNS)
			} else {
				one.Record(u, rec.UsageState == "partial", time.Duration(rec.DurationNS))
			}
			book.mu.Lock()
			defer book.mu.Unlock()
			switch purpose {
			case "writer":
				book.maintenance.Writer.Add(one)
				pending.Writer.Add(one)
			case "sizing":
				book.maintenance.Sizing.Add(one)
				pending.Sizing.Add(one)
			default:
				book.task.Add(one)
			}
			logger.From(ctx).Infof("Provider attempt: purpose=%s start=%s end=%s status=%d state=%s usage=%s", purpose, rec.Started.Format(time.RFC3339Nano), rec.Ended.Format(time.RFC3339Nano), rec.Status, rec.UsageState, data)
		})
	})
}

func (b *runUsage) total() core.TokenTotals {
	result := b.task
	result.Add(b.maintenance.Writer)
	result.Add(b.maintenance.Sizing)
	return result
}

func (env *turnEnv) reportTotals() {
	if env.cfg.Budget != nil {
		env.notifier.Promptf("%s\n", env.cfg.Budget.Summary())
	}
	b := &env.usage
	b.mu.Lock()
	defer b.mu.Unlock()
	total := b.total()
	if total.Attempts <= 1 {
		return
	}
	var parts []string
	for _, p := range []struct {
		name string
		t    core.TokenTotals
	}{{"task", b.task}, {"writer", b.maintenance.Writer}, {"sizing", b.maintenance.Sizing}} {
		if p.t.Attempts > 0 {
			parts = append(parts, fmt.Sprintf("%s %s in %s", p.name, p.t, p.t.Elapsed.Round(time.Millisecond)))
		}
	}
	env.notifier.Promptf("Run total: %s in %s | %s\n", total, time.Since(b.started).Round(time.Millisecond), strings.Join(parts, " | "))
}
