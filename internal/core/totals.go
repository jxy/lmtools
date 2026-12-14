package core

import (
	"fmt"
	"time"
)

// TokenTotals counts input once including the cached part on every wire.
// Cache and reasoning figures are details, never additional output.
type TokenTotals struct {
	Attempts, Unknown, Partial            int
	Input, Output, Read, Write, Reasoning int64
	Elapsed                               time.Duration
}
type Maintenance struct{ Writer, Sizing TokenTotals }

func (t *TokenTotals) Add(u TokenTotals) {
	t.Attempts += u.Attempts
	t.Unknown += u.Unknown
	t.Partial += u.Partial
	t.Input += u.Input
	t.Output += u.Output
	t.Read += u.Read
	t.Write += u.Write
	t.Reasoning += u.Reasoning
	t.Elapsed += u.Elapsed
}

func (t *TokenTotals) Record(u *Usage, partial bool, elapsed time.Duration) {
	t.Attempts++
	t.Elapsed += elapsed
	if u == nil || !u.hasAny() {
		t.Unknown++
		return
	}
	if partial || u.Partial || u.InputTokens == nil || u.OutputTokens == nil || *u.InputTokens < 0 || *u.OutputTokens < 0 {
		t.Partial++
	}
	add := func(dst *int64, v *int) {
		if v != nil && *v >= 0 {
			*dst += int64(*v)
		}
	}
	add(&t.Input, u.InputTokens)
	add(&t.Output, u.OutputTokens)
	add(&t.Read, u.CacheReadInputTokens)
	add(&t.Write, u.CacheCreationInputTokens)
	if !u.CacheReadIncluded {
		add(&t.Input, u.CacheReadInputTokens)
	}
	add(&t.Input, u.CacheCreationInputTokens)
	add(&t.Reasoning, u.ReasoningTokens)
}

func (t TokenTotals) String() string {
	return fmt.Sprintf("%d attempts, input %d (read %d, write %d), output %d (reasoning %d), unknown %d, partial %d", t.Attempts, t.Input, t.Read, t.Write, t.Output, t.Reasoning, t.Unknown, t.Partial)
}
