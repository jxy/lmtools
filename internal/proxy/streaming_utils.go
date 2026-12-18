package proxy

import "math"

// streaming_utils.go - Centralized utilities for streaming and format conversions

// MapStopReasonToOpenAIFinishReason maps Anthropic stop reasons to OpenAI finish reasons
func MapStopReasonToOpenAIFinishReason(stopReason string) string {
	switch stopReason {
	case "end_turn":
		return "stop"
	case "max_tokens", "model_context_window_exceeded":
		return "length"
	case "refusal":
		return "content_filter"
	case "tool_use":
		return "tool_calls"
	default:
		return stopReason
	}
}

// MapOpenAIFinishReasonToStopReason maps OpenAI finish reasons to Anthropic stop reasons
func MapOpenAIFinishReasonToStopReason(finishReason string) string {
	switch finishReason {
	case "stop":
		return "end_turn"
	case "length":
		return "max_tokens"
	case "content_filter":
		return "refusal"
	case "tool_calls":
		return "tool_use"
	default:
		return finishReason
	}
}

// Converted Responses use the same terminal state for JSON and SSE.
func responsesIncompleteReason(finish string) string {
	switch finish {
	case "length", "max_tokens":
		return "max_output_tokens"
	case "content_filter":
		return "content_filter"
	}
	return ""
}

// combineOpenAIFinishReason keeps the most severe finish reason seen across choices.
func combineOpenAIFinishReason(current, next string) string {
	if openAIFinishReasonPriority(next) > openAIFinishReasonPriority(current) {
		return next
	}
	return current
}

func openAIFinishReasonPriority(reason string) int {
	switch reason {
	case "":
		return 0
	case "stop":
		return 1
	case "tool_calls", "function_call":
		return 2
	case "length", "max_tokens":
		return 3
	case "content_filter":
		return 4
	default:
		return 2
	}
}

// combineAnthropicStopReason keeps the most severe stop reason seen across choices.
func combineAnthropicStopReason(current, next string) string {
	if anthropicStopReasonPriority(next) > anthropicStopReasonPriority(current) {
		return next
	}
	return current
}

func anthropicStopReasonPriority(reason string) int {
	switch reason {
	case "":
		return 0
	case "end_turn":
		return 1
	case "tool_use":
		return 2
	case "max_tokens":
		return 3
	case "refusal", "content_filter":
		return 4
	default:
		return 2
	}
}

// Messages separates cache reads and writes from ordinary input. OpenAI
// includes both in the total. Ignore an inconsistent breakdown.
func cacheTotal(read, write *int, limit int) (int, bool) {
	total := 0
	for _, count := range []*int{read, write} {
		if count == nil {
			continue
		}
		if *count < 0 || *count > limit-total {
			return 0, false
		}
		total += *count
	}
	return total, true
}

// AnthropicUsageToOpenAI converts Anthropic usage to OpenAI format
func AnthropicUsageToOpenAI(usage *AnthropicUsage) *OpenAIUsage {
	if usage == nil {
		return nil
	}
	openAIUsage := &OpenAIUsage{
		PromptTokens:     usage.InputTokens,
		CompletionTokens: usage.OutputTokens,
	}
	read, write := usage.CacheReadInputTokens, usage.CacheCreationInputTokens
	if total, ok := cacheTotal(read, write, math.MaxInt-usage.InputTokens); ok && (read != nil || write != nil) {
		openAIUsage.PromptTokens += total
		openAIUsage.PromptTokensDetails = &OpenAITokenDetails{CachedTokens: read, CacheWriteTokens: write}
	}
	openAIUsage.TotalTokens = openAIUsage.PromptTokens + usage.OutputTokens
	if usage.OutputTokensDetails != nil {
		openAIUsage.CompletionTokensDetails = &OpenAICompletionTokenDetails{
			ReasoningTokens: usage.OutputTokensDetails.ThinkingTokens,
		}
	}
	return openAIUsage
}

// OpenAIUsageToAnthropic converts OpenAI usage to Anthropic format
func OpenAIUsageToAnthropic(usage *OpenAIUsage) *AnthropicUsage {
	if usage == nil {
		return nil
	}
	anthropicUsage := &AnthropicUsage{
		InputTokens:  usage.PromptTokens,
		OutputTokens: usage.CompletionTokens,
	}
	if d := usage.PromptTokensDetails; d != nil {
		if total, ok := cacheTotal(d.CachedTokens, d.CacheWriteTokens, usage.PromptTokens); ok {
			anthropicUsage.InputTokens -= total
			anthropicUsage.CacheReadInputTokens = d.CachedTokens
			anthropicUsage.CacheCreationInputTokens = d.CacheWriteTokens
		}
	}
	if usage.CompletionTokensDetails != nil {
		anthropicUsage.OutputTokensDetails = &AnthropicOutputTokensDetails{
			ThinkingTokens: usage.CompletionTokensDetails.ReasoningTokens,
		}
	}
	return anthropicUsage
}

// Google uses STOP for both text and calls. A call can precede the finish chunk.
func googleStopReason(finish, category string, hasCalls bool) string {
	switch {
	case category != "":
		return "refusal"
	case finish == "MAX_TOKENS":
		return "max_tokens"
	case finish == "STOP" && hasCalls:
		return "tool_use"
	case finish != "":
		return "end_turn"
	default:
		return ""
	}
}
