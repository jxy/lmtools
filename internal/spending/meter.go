// Package spending tracks opt-in, process-wide limits on lmc generations.
// The caller serializes model requests. Usage arrives after each exchange,
// so a limit controls the next send and cannot revoke a completed reply.
package spending

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"lmtools/internal/attempt"
	"lmtools/internal/core"
	"math"
	"math/big"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"
)

type rates struct{ input, read, short, hour, output *big.Rat }

type Meter struct {
	mu        sync.Mutex
	maxTokens int64
	maxUSD    *big.Rat
	prices    map[string]rates
	date      string
	tokens    int64
	cost      big.Rat
	stopped   error
}

var (
	ErrStopped = errors.New("spending limit")
	amount     = regexp.MustCompile(`^(?:[0-9]+(?:\.[0-9]+)?|\.[0-9]+)$`)
)

func decimal(s string) (*big.Rat, error) {
	if len(s) > 48 || !amount.MatchString(s) {
		return nil, fmt.Errorf("expected a nonnegative decimal number")
	}
	n, ok := new(big.Rat).SetString(s)
	if !ok {
		return nil, errors.New("invalid amount")
	}
	return n, nil
}

func New(tokens int64, dollars, path string) (*Meter, error) {
	if tokens < 0 {
		return nil, errors.New("-max-total-tokens must be nonnegative")
	}
	if dollars == "" && path == "" && tokens == 0 {
		return nil, nil
	}
	m := &Meter{maxTokens: tokens}
	if dollars == "" && path == "" {
		return m, nil
	}
	if path == "" || dollars == "" {
		return nil, errors.New("use -max-cost and -prices together")
	}
	maxUSD, err := decimal(dollars)
	if err != nil || maxUSD.Sign() <= 0 {
		return nil, errors.New("-max-cost must be a positive decimal amount in USD")
	}
	m.maxUSD = maxUSD
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read -prices: %w", err)
	}
	var table struct {
		Date   string
		Models map[string]struct{ Input, Read, Write5m, Write1h, Output json.Number }
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if err = d.Decode(&table); err != nil {
		return nil, fmt.Errorf("decode -prices: %w", err)
	}
	if d.Decode(new(any)) != io.EOF || len(table.Models) == 0 {
		return nil, errors.New("expected a single -prices table with Models")
	}
	if _, err = time.Parse("2006-01-02", table.Date); err != nil {
		return nil, errors.New("-prices requires Date in YYYY-MM-DD format")
	}
	m.date = table.Date
	m.prices = make(map[string]rates, len(table.Models))
	for name, r := range table.Models {
		if strings.TrimSpace(name) == "" {
			return nil, errors.New("empty model in -prices")
		}
		var v [5]*big.Rat
		for i, n := range []json.Number{r.Input, r.Read, r.Write5m, r.Write1h, r.Output} {
			v[i], err = decimal(n.String())
			if err != nil || ((i == 0 || i == 4) && v[i].Sign() == 0) {
				return nil, fmt.Errorf("missing or invalid -prices rate %s for %q", []string{"Input", "Read", "Write5m", "Write1h", "Output"}[i], name)
			}
		}
		m.prices[name] = rates{v[0], v[1], v[2], v[3], v[4]}
	}
	return m, nil
}

// Check also runs before a model change can resolve pending calls.
func (m *Meter) Check(model string) error {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.stopped != nil {
		return m.stopped
	}
	if m.maxUSD != nil {
		if _, ok := m.prices[model]; !ok {
			return fmt.Errorf("%w: no -prices entry for %q", ErrStopped, model)
		}
	}
	return nil
}

func (m *Meter) stop(reason string) { m.stopped = fmt.Errorf("%w: %s", ErrStopped, reason) }

func usd(value *big.Rat) string {
	s := strings.TrimRight(strings.TrimRight(value.FloatString(12), "0"), ".")
	if s == "0" && value.Sign() > 0 {
		return "<$0.000000000001"
	}
	return "$" + s
}

func (m *Meter) Record(model string, rec attempt.Record, u *core.Usage) {
	if m == nil || rec.Wire == "count_tokens" {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.stopped != nil {
		return
	}
	if rec.UsageState != "final" || u == nil || u.Partial || u.InputTokens == nil || u.OutputTokens == nil {
		m.stop("incomplete usage, cannot determine remaining budget")
		return
	}
	var total core.TokenTotals
	total.Record(u, false, 0)
	if total.Partial != 0 || total.Input < 0 || total.Output < 0 || total.Read > total.Input || total.Write > total.Input-total.Read {
		m.stop("inconsistent provider counts")
		return
	}
	// Google reports thoughts separately. Other supported wires include
	// reasoning in output. A larger reported total also counts toward the cap.
	output := total.Output
	if rec.Wire == "google" {
		if total.Reasoning > math.MaxInt64-output {
			m.stop("token count overflow")
			return
		}
		output += total.Reasoning
	}
	if output > math.MaxInt64-total.Input {
		m.stop("token count overflow")
		return
	}
	n := total.Input + output
	if u.TotalTokens != nil && int64(*u.TotalTokens) > n {
		n = int64(*u.TotalTokens)
		output = n - total.Input
	}
	if n > math.MaxInt64-m.tokens {
		m.stop("token count overflow")
		return
	}
	m.tokens += n
	if m.maxUSD != nil {
		r, ok := m.prices[rec.ServedModel]
		if !ok {
			r, ok = m.prices[model]
		}
		if !ok {
			m.stop("no model price")
			return
		}
		split, _ := rec.Usage["cache_creation"].(map[string]any)
		hour, _ := split["ephemeral_1h_input_tokens"].(int64)
		short, _ := split["ephemeral_5m_input_tokens"].(int64)
		if hour < 0 || short < 0 || hour > total.Write || short > total.Write-hour {
			m.stop("inconsistent cache write counts")
			return
		}
		// For an unspecified lifetime use the more expensive configured rate.
		other := r.short
		if r.hour.Cmp(other) > 0 {
			other = r.hour
		}
		add := func(tokens int64, rate *big.Rat) {
			if tokens != 0 {
				m.cost.Add(&m.cost, new(big.Rat).Mul(big.NewRat(tokens, 1000000), rate))
			}
		}
		add(total.Input-total.Read-total.Write, r.input)
		add(total.Read, r.read)
		add(hour, r.hour)
		add(short, r.short)
		add(total.Write-hour-short, other)
		add(output, r.output)
	}
	if m.maxTokens > 0 && m.tokens >= m.maxTokens {
		m.stop(fmt.Sprintf("-max-total-tokens %d reached (%d used)", m.maxTokens, m.tokens))
	} else if m.maxUSD != nil && m.cost.Cmp(m.maxUSD) >= 0 {
		m.stop(fmt.Sprintf("-max-cost %s reached (%s estimated)", usd(m.maxUSD), usd(&m.cost)))
	}
}

func (m *Meter) Remaining() string {
	if m == nil {
		return ""
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.stopped != nil {
		return m.stopped.Error()
	}
	var parts []string
	if m.maxTokens > 0 {
		parts = append(parts, fmt.Sprintf("%d tokens", m.maxTokens-m.tokens))
	}
	if m.maxUSD != nil {
		parts = append(parts, usd(new(big.Rat).Sub(m.maxUSD, &m.cost)))
	}
	return "budget left " + strings.Join(parts, ", ")
}

func (m *Meter) Summary() string {
	if m == nil {
		return ""
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	s := fmt.Sprintf("Budget: %d tokens", m.tokens)
	if m.maxTokens > 0 {
		s += fmt.Sprintf(" of %d", m.maxTokens)
	}
	if m.maxUSD != nil {
		s += fmt.Sprintf(", %s of %s at %s rates", usd(&m.cost), usd(m.maxUSD), m.date)
	}
	if m.stopped != nil {
		s += " | " + m.stopped.Error()
	}
	return s
}
