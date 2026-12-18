package proxy

import (
	"context"
	"fmt"
	"lmtools/internal/core"
)

// ConvertAnthropicToGoogle converts an Anthropic request to Google AI format
func ConvertAnthropicToGoogle(ctx context.Context, req *AnthropicRequest) (*GoogleRequest, error) {
	warnAnthropicRequestDropsForGoogle(ctx, req)

	if req.System != nil {
		if _, err := extractSystemContent(req.System); err != nil {
			return nil, fmt.Errorf("failed to extract system content: %w", err)
		}
	}

	typed := AnthropicRequestToTyped(req)
	if req.OutputConfig != nil {
		typed.ReasoningEffort = anthropicEffortToOpenAIReasoningEffort(req.OutputConfig.Effort)
	}
	if typed.ReasoningEffort == "" && req.Thinking != nil && (req.Thinking.Type == "enabled" || req.Thinking.Type == "adaptive") {
		typed.ReasoningEffort = "high"
	}
	return TypedToGoogleRequest(typed, req.Model, req.TopK)
}

// ConvertGoogleToAnthropic converts a Google AI response to Anthropic format
func ConvertGoogleToAnthropic(resp *GoogleResponse, originalModel string) *AnthropicResponse {
	return ConvertGoogleToAnthropicWithToolNameRegistry(resp, originalModel, nil)
}

// ConvertGoogleToAnthropicWithToolNameRegistry converts a Google AI response to
// Anthropic format while restoring original custom-tool metadata when known.
func ConvertGoogleToAnthropicWithToolNameRegistry(resp *GoogleResponse, originalModel string, registry responseToolNameRegistry) *AnthropicResponse {
	anthResp := &AnthropicResponse{
		Type:  "message",
		Model: originalModel,
		Role:  core.RoleAssistant,
	}

	// Set usage if available
	if resp.UsageMetadata != nil {
		anthResp.Usage = &AnthropicUsage{
			InputTokens:  resp.UsageMetadata.PromptTokenCount,
			OutputTokens: resp.UsageMetadata.CandidatesTokenCount,
		}
	}

	// Convert candidates to content blocks
	content := []AnthropicContentBlock{}

	if resp.PromptFeedback != nil && core.GoogleBlockReason(resp.PromptFeedback.BlockReason, "") != "" {
		anthResp.StopReason = "refusal"
		anthResp.Content = content
		return anthResp
	}

	if len(resp.Candidates) > 0 {
		candidate := resp.Candidates[0]
		hasCalls := false

		for _, part := range candidate.Content.Parts {
			if part.Text != "" {
				content = append(content, AnthropicContentBlock{
					Type: "text",
					Text: part.Text,
				})
			} else if part.FunctionCall != nil {
				hasCalls = true
				toolID := part.FunctionCall.ID
				if toolID == "" {
					toolID = generateToolUseID()
				}
				name := part.FunctionCall.Name
				namespace := ""
				originalName := name
				toolType := ""
				if mapping, ok := registry.resolve(name, ""); ok {
					namespace = mapping.Namespace
					originalName = mapping.Name
					toolType = mapping.Type
					name = mapping.Name
				}
				block := AnthropicContentBlock{
					Type:         "tool_use",
					ID:           toolID,
					Namespace:    namespace,
					OriginalName: originalName,
					Name:         name,
					Input:        part.FunctionCall.Args,
				}
				if toolType == "custom" {
					input := anthropicCustomToolInput(part.FunctionCall.Args, "")
					block.ToolType = "custom"
					block.Input = map[string]interface{}{core.CustomToolInputField: input}
					block.InputString = input
				}
				content = append(content, block)
			}
		}

		finish := candidate.FinishReason
		reason := googleStopReason(finish, core.GoogleBlockReason("", finish), hasCalls)
		anthResp.StopReason = firstNonEmpty(reason, "end_turn")
	}

	anthResp.Content = content
	return anthResp
}
