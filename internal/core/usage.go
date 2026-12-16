package core

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
)

// Usage captures the token counts a provider reported for one response.
// Fields are pointers so a count the provider did not report stays
// distinguishable from a reported zero; Anthropic reports no total, and
// legacy Argo reports nothing at all.
type Usage struct {
	// Partial marks a running count retained without a final update.
	Partial                  bool `json:",omitempty"`
	InputTokens              *int
	OutputTokens             *int
	TotalTokens              *int
	CacheReadInputTokens     *int
	CacheCreationInputTokens *int
	ReasoningTokens          *int
	// CacheReadIncluded is the stored scope for both cache counters.
	CacheReadIncluded bool
	ReasoningIncluded bool
}

// MeasuredInput returns the prompt footprint for a sizing probe. On Anthropic
// wire, ordinary, cache-read and cache-creation input are disjoint. Chat,
// Responses and Gemini's reported prompt counts already include cached input.
func (u *Usage) MeasuredInput(cfg RequestOptions) (int, bool) {
	if u == nil || u.InputTokens == nil || *u.InputTokens < 0 {
		return 0, false
	}
	n := *u.InputTokens
	if effectiveResponseProvider(cfg) == "anthropic" {
		for _, v := range []*int{u.CacheReadInputTokens, u.CacheCreationInputTokens} {
			if v != nil && *v > 0 {
				if *v > int(^uint(0)>>1)-n {
					return 0, false
				}
				n += *v
			}
		}
	}
	return n, n > 0
}

// usageEnvelope matches every location the supported providers put token
// counts: top-level `usage` (Anthropic Messages, OpenAI Chat Completions and
// embeddings, OpenAI Responses), top-level `usageMetadata` (Google),
// `message.usage` (Anthropic `message_start` stream events), and
// `response.usage` (OpenAI Responses stream events). The nested fields stay
// raw so a `message` or `response` value that is not an object — legacy
// Argo's string response — cannot fail the decode.
type usageEnvelope struct {
	Usage         json.RawMessage `json:"usage"`
	UsageMetadata json.RawMessage `json:"usageMetadata"`
	Message       json.RawMessage `json:"message"`
	Response      json.RawMessage `json:"response"`
}

// OpenAIInputDetails holds the part of Chat or Responses input that
// a gateway attributes to cache reads, cache writes or audio.
type OpenAIInputDetails struct {
	CachedTokens     *int `json:"cached_tokens,omitempty"`
	CacheWriteTokens *int `json:"cache_write_tokens,omitempty"`
	AudioTokens      int  `json:"audio_tokens,omitempty"`
}

// wireUsage is the union of the `usage` object spellings on the supported
// wires. The key sets are disjoint — OpenAI Chat Completions counts
// prompt/completion tokens, Anthropic and OpenAI Responses count input/output
// tokens, and each wire nests its details under its own key — so one decode
// serves every `usage` object without knowing which provider wrote it.
type wireUsage struct {
	PromptTokens     *int `json:"prompt_tokens"`
	CompletionTokens *int `json:"completion_tokens"`
	InputTokens      *int `json:"input_tokens"`
	OutputTokens     *int `json:"output_tokens"`
	TotalTokens      *int `json:"total_tokens"`

	CacheReadInputTokens     *int `json:"cache_read_input_tokens"`
	CacheCreationInputTokens *int `json:"cache_creation_input_tokens"`
	CacheCreation            struct {
		Five *int `json:"ephemeral_5m_input_tokens"`
		Hour *int `json:"ephemeral_1h_input_tokens"`
	} `json:"cache_creation"`

	PromptTokensDetails     OpenAIInputDetails `json:"prompt_tokens_details"`
	CompletionTokensDetails struct {
		ReasoningTokens *int `json:"reasoning_tokens"`
	} `json:"completion_tokens_details"`
	InputTokensDetails  OpenAIInputDetails `json:"input_tokens_details"`
	OutputTokensDetails struct {
		ReasoningTokens *int `json:"reasoning_tokens"`
		ThinkingTokens  *int `json:"thinking_tokens"`
	} `json:"output_tokens_details"`
}

// UsageFromPayload extracts token counts from a provider response body or
// stream event payload, and returns nil when the payload carries none.
// The notifier displays these counts. Context sizing uses MeasuredInput to
// select the provider's reported input total when a measurement is required.
func UsageFromPayload(data []byte) *Usage {
	envelope, ok := decodeUsageEnvelope(data)
	if !ok {
		return nil
	}
	if usage := usageFromWireObject(envelope.Usage); usage != nil {
		return usage
	}
	if usage := usageFromGoogleMetadata(envelope.UsageMetadata); usage != nil {
		return usage
	}
	// One nesting level covers the two stream envelopes; the inner objects put
	// their counts under `usage` directly.
	for _, nested := range [][]byte{envelope.Message, envelope.Response} {
		inner, ok := decodeUsageEnvelope(nested)
		if !ok {
			continue
		}
		if usage := usageFromWireObject(inner.Usage); usage != nil {
			return usage
		}
	}
	return nil
}

func decodeUsageEnvelope(data []byte) (usageEnvelope, bool) {
	var envelope usageEnvelope
	if len(data) == 0 || bytes.Equal(bytes.TrimSpace(data), []byte("null")) {
		return envelope, false
	}
	if err := json.Unmarshal(data, &envelope); err != nil {
		return usageEnvelope{}, false
	}
	return envelope, true
}

func usageFromWireObject(raw json.RawMessage) *Usage {
	if len(raw) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return nil
	}
	var wire wireUsage
	if err := json.Unmarshal(raw, &wire); err != nil {
		return nil
	}

	usage := &Usage{
		InputTokens:              firstReported(wire.InputTokens, wire.PromptTokens),
		OutputTokens:             firstReported(wire.OutputTokens, wire.CompletionTokens),
		TotalTokens:              wire.TotalTokens,
		CacheReadInputTokens:     firstReported(wire.CacheReadInputTokens, wire.PromptTokensDetails.CachedTokens, wire.InputTokensDetails.CachedTokens),
		CacheCreationInputTokens: firstReported(wire.CacheCreationInputTokens, wire.PromptTokensDetails.CacheWriteTokens, wire.InputTokensDetails.CacheWriteTokens),
		ReasoningTokens: firstReported(
			wire.CompletionTokensDetails.ReasoningTokens,
			wire.OutputTokensDetails.ReasoningTokens,
			wire.OutputTokensDetails.ThinkingTokens,
		),
	}
	// Some gateways report only the lifetime breakdown. Prefer the total
	// when it is present, including an explicit zero.
	if write := wire.CacheCreation; usage.CacheCreationInputTokens == nil && (write.Five != nil || write.Hour != nil) {
		total := 0
		for _, n := range []*int{write.Five, write.Hour} {
			if n != nil && *n >= 0 && *n <= int(^uint(0)>>1)-total {
				total += *n
			}
		}
		usage.CacheCreationInputTokens = &total
	}
	usage.CacheReadIncluded = wire.CacheReadInputTokens == nil &&
		(wire.PromptTokensDetails.CachedTokens != nil || wire.PromptTokensDetails.CacheWriteTokens != nil ||
			wire.InputTokensDetails.CachedTokens != nil || wire.InputTokensDetails.CacheWriteTokens != nil)
	usage.ReasoningIncluded = wire.CompletionTokensDetails.ReasoningTokens != nil || wire.OutputTokensDetails.ReasoningTokens != nil || wire.OutputTokensDetails.ThinkingTokens != nil
	if !usage.hasAny() {
		return nil
	}
	return usage
}

func usageFromGoogleMetadata(raw json.RawMessage) *Usage {
	if len(raw) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return nil
	}
	var meta struct {
		PromptTokenCount        *int `json:"promptTokenCount"`
		CandidatesTokenCount    *int `json:"candidatesTokenCount"`
		TotalTokenCount         *int `json:"totalTokenCount"`
		CachedContentTokenCount *int `json:"cachedContentTokenCount"`
		ThoughtsTokenCount      *int `json:"thoughtsTokenCount"`
	}
	if err := json.Unmarshal(raw, &meta); err != nil {
		return nil
	}

	usage := &Usage{
		InputTokens:          meta.PromptTokenCount,
		OutputTokens:         meta.CandidatesTokenCount,
		TotalTokens:          meta.TotalTokenCount,
		CacheReadInputTokens: meta.CachedContentTokenCount,
		CacheReadIncluded:    meta.CachedContentTokenCount != nil,
		ReasoningTokens:      meta.ThoughtsTokenCount,
	}
	if !usage.hasAny() {
		return nil
	}
	return usage
}

func firstReported(values ...*int) *int {
	for _, value := range values {
		if value != nil {
			return value
		}
	}
	return nil
}

func (u *Usage) hasAny() bool {
	return u.InputTokens != nil || u.OutputTokens != nil || u.TotalTokens != nil ||
		u.CacheReadInputTokens != nil || u.CacheCreationInputTokens != nil || u.ReasoningTokens != nil
}

// countsNothing reports whether u holds counts and every one is zero.
func (u *Usage) countsNothing() bool {
	if u == nil || !u.hasAny() {
		return false
	}
	for _, count := range []*int{u.InputTokens, u.OutputTokens, u.TotalTokens, u.CacheReadInputTokens, u.CacheCreationInputTokens, u.ReasoningTokens} {
		if count != nil && *count != 0 {
			return false
		}
	}
	return true
}

// MergedWith returns the union of u and next, preferring next where both
// report a count. Streams need the merge because providers split one
// response's counts across events: Anthropic reports input tokens on
// `message_start` and final output tokens on `message_delta`.
func (u *Usage) MergedWith(next *Usage) *Usage {
	if u == nil {
		return next
	}
	if next == nil {
		return u
	}
	merged := *u
	merged.InputTokens = firstReported(next.InputTokens, u.InputTokens)
	merged.OutputTokens = firstReported(next.OutputTokens, u.OutputTokens)
	merged.TotalTokens = firstReported(next.TotalTokens, u.TotalTokens)
	merged.CacheReadInputTokens = firstReported(next.CacheReadInputTokens, u.CacheReadInputTokens)
	merged.CacheCreationInputTokens = firstReported(next.CacheCreationInputTokens, u.CacheCreationInputTokens)
	merged.ReasoningTokens = firstReported(next.ReasoningTokens, u.ReasoningTokens)
	if next.CacheReadInputTokens != nil || next.CacheCreationInputTokens != nil {
		merged.CacheReadIncluded = next.CacheReadIncluded
	}
	if next.ReasoningTokens != nil {
		merged.ReasoningIncluded = next.ReasoningIncluded
	}
	return &merged
}

// DisplaySummary groups details included in the reported token counts.
func (u *Usage) DisplaySummary() string {
	if u == nil {
		return ""
	}
	var parts []string
	add := func(label string, value *int, detail string, count *int, included bool) {
		if value == nil {
			return
		}
		part := fmt.Sprintf("%s %d", label, *value)
		if included && count != nil && *count != 0 {
			part += fmt.Sprintf(" (%s %d)", detail, *count)
		}
		parts = append(parts, part)
	}
	add("input", u.InputTokens, "cached", u.CacheReadInputTokens, u.CacheReadIncluded)
	add("output", u.OutputTokens, "reasoning", u.ReasoningTokens, u.ReasoningIncluded)
	detail := func(label string, value *int, grouped bool) {
		if !grouped && value != nil && *value != 0 {
			add(label, value, "", nil, false)
		}
	}
	detail("cache read", u.CacheReadInputTokens, u.CacheReadIncluded && u.InputTokens != nil)
	detail("cache write", u.CacheCreationInputTokens, false)
	detail("reasoning", u.ReasoningTokens, u.ReasoningIncluded && u.OutputTokens != nil)
	add("total", u.TotalTokens, "", nil, false)
	return strings.Join(parts, " | ")
}

// notifyTokenUsage reports a response's token counts on the diagnostic
// stream. It runs after response presentation is finalized and before any tool
// approval prompt or execution the response goes on to trigger.
func notifyTokenUsage(notifier Notifier, usage *Usage, toolCalls bool) {
	if notifier == nil {
		return
	}
	if usage.countsNothing() {
		// A provider that refused a prompt, as a content filter does, reports
		// every count as zero; a line of zeros says nothing the error that
		// follows does not.
		usage = nil
	}
	if reporter, ok := notifier.(interface{ ReportUsage(*Usage, bool) }); ok {
		reporter.ReportUsage(usage, toolCalls)
		return
	}
	if usage != nil {
		notifier.Infof("Tokens: %s", usage.DisplaySummary())
	}
}

// ModelFromPayload reads the model a response or stream event names: the
// top-level model (Anthropic, OpenAI Chat and Responses), Google's
// modelVersion, or the model inside an Anthropic message_start or a
// Responses event. It returns "" when the payload names none.
func ModelFromPayload(data []byte) string {
	var envelope struct {
		Model        string `json:"model"`
		ModelVersion string `json:"modelVersion"`
		Message      struct {
			Model string `json:"model"`
		} `json:"message"`
		Response struct {
			Model string `json:"model"`
		} `json:"response"`
	}
	if json.Unmarshal(data, &envelope) != nil {
		return ""
	}
	for _, model := range []string{envelope.Model, envelope.ModelVersion, envelope.Message.Model, envelope.Response.Model} {
		if model != "" {
			return model
		}
	}
	return ""
}
