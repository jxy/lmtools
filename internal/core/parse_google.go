package core

import (
	"encoding/json"
	"fmt"
	"sync/atomic"
)

// NOTE: Tool support for Google provider:
// - Direct Google provider (using Google API directly): SUPPORTS tools
// - Google models via Argo provider: SUPPORT tool-shaped responses routed through Google format
// This file implements Google-format tool parsing.

// googleToolCallCounter is used to generate unique IDs for Google tool calls
var googleToolCallCounter uint64

// generateGoogleToolCallID creates a unique ID for tool calls (used by Google which doesn't provide IDs)
func generateGoogleToolCallID() string {
	n := atomic.AddUint64(&googleToolCallCounter, 1)
	return fmt.Sprintf("call_%d", n)
}

// Google reports blocked prompts before producing candidates and blocked
// generations on a candidate. Only a rating marked blocked identifies the cause.
type googleFeedback struct {
	BlockReason   string `json:"blockReason"`
	FinishReason  string `json:"finishReason"`
	SafetyRatings []struct {
		Category string `json:"category"`
		Blocked  bool   `json:"blocked"`
	} `json:"safetyRatings"`
}

// GoogleBlockReason identifies a blocked prompt or candidate. A prompt
// block has no candidate and therefore no finish reason.
func GoogleBlockReason(prompt, finish string) string {
	if prompt != "" && prompt != "BLOCK_REASON_UNSPECIFIED" {
		return prompt
	}
	switch finish {
	case "SAFETY", "RECITATION", "BLOCKLIST", "PROHIBITED_CONTENT", "SPII", "IMAGE_SAFETY", "IMAGE_PROHIBITED_CONTENT", "IMAGE_RECITATION":
		return finish
	}
	return ""
}

func (f googleFeedback) blockCategory() string {
	reason := GoogleBlockReason(f.BlockReason, f.FinishReason)
	if reason == "" {
		return ""
	}
	for _, rating := range f.SafetyRatings {
		if rating.Blocked && rating.Category != "" {
			return rating.Category
		}
	}
	return reason
}

func (r Response) withGoogleFinish(reason, category string) Response {
	switch {
	case category != "":
		r.IncompleteReason, r.RefusalCategory = "refusal", category
	case reason == "MAX_TOKENS":
		r.IncompleteReason = "max_output_tokens"
	case reason != "" && reason != "STOP" && len(r.ToolCalls) > 0:
		r.IncompleteReason = reason
	}
	return r
}

func parseGoogleResponseDetailed(data []byte, isEmbed bool) (Response, error) {
	if isEmbed {
		// Google AI doesn't support embeddings through this interface
		return Response{}, fmt.Errorf("google provider does not support embedding mode")
	}

	var resp struct {
		PromptFeedback googleFeedback `json:"promptFeedback"`
		Candidates     []struct {
			Content struct {
				Parts []struct {
					Text             string `json:"text"`
					ThoughtSignature string `json:"thoughtSignature"`
					FunctionCall     *struct {
						Name string                 `json:"name"`
						Args map[string]interface{} `json:"args"`
					} `json:"functionCall"`
				} `json:"parts"`
				Role string `json:"role"`
			} `json:"content"`
			googleFeedback
		} `json:"candidates"`
		Error *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
			Status  string `json:"status"`
		} `json:"error"`
	}

	if err := json.Unmarshal(data, &resp); err != nil {
		return Response{}, fmt.Errorf("failed to decode response: %w", err)
	}

	if resp.Error != nil {
		return Response{}, fmt.Errorf("API error: %s (code: %d, status: %s)",
			resp.Error.Message, resp.Error.Code, resp.Error.Status)
	}

	if category := resp.PromptFeedback.blockCategory(); category != "" {
		return Response{}.withGoogleFinish("", category), nil
	}
	if len(resp.Candidates) == 0 {
		return Response{}, fmt.Errorf("no candidates in response")
	}

	var text string
	var toolCalls []ToolCall
	var thoughtSignature string
	var blocks []Block

	for _, part := range resp.Candidates[0].Content.Parts {
		if part.ThoughtSignature != "" {
			blocks = append(blocks, ReasoningBlock{
				Provider:  "google",
				Type:      "thought_signature",
				Signature: part.ThoughtSignature,
			})
		}
		if part.Text != "" {
			text += part.Text
			blocks = append(blocks, TextBlock{Text: part.Text})
		}
		if part.ThoughtSignature != "" && part.FunctionCall == nil {
			thoughtSignature = part.ThoughtSignature
		}
		if part.FunctionCall != nil {
			// Convert args to JSON
			argsJSON, _ := json.Marshal(part.FunctionCall.Args)
			toolCalls = append(toolCalls, ToolCall{
				ID:               generateGoogleToolCallID(),
				Name:             part.FunctionCall.Name,
				Args:             argsJSON,
				ThoughtSignature: part.ThoughtSignature,
			})
			blocks = append(blocks, ToolUseBlock{
				ID:    toolCalls[len(toolCalls)-1].ID,
				Name:  part.FunctionCall.Name,
				Input: argsJSON,
			})
		}
	}

	return Response{
		Text: text, ToolCalls: toolCalls, ThoughtSignature: thoughtSignature, Blocks: blocks,
	}.withGoogleFinish(resp.Candidates[0].FinishReason, resp.Candidates[0].blockCategory()), nil
}
