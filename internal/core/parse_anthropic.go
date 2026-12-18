package core

import (
	"encoding/json"
	"fmt"
	"strings"
)

type anthropicStopDetails struct {
	Category string `json:"category"`
}

func anthropicIncompleteReason(reason string) string {
	switch reason {
	case "max_tokens":
		return "max_output_tokens"
	case "model_context_window_exceeded", "refusal":
		return reason
	}
	return ""
}

func parseAnthropicResponse(data []byte, isEmbed bool) (Response, error) {
	if isEmbed {
		// Anthropic doesn't support embeddings
		return Response{}, fmt.Errorf("anthropic provider does not support embedding mode")
	}

	var resp struct {
		StopReason  string               `json:"stop_reason"`
		StopDetails anthropicStopDetails `json:"stop_details"`
		Content     []json.RawMessage    `json:"content"`
		Error       *struct {
			Type    string `json:"type"`
			Message string `json:"message"`
		} `json:"error"`
	}

	if err := json.Unmarshal(data, &resp); err != nil {
		return Response{}, fmt.Errorf("failed to decode response: %w", err)
	}

	if resp.Error != nil {
		return Response{}, fmt.Errorf("API error: %s (type: %s)", resp.Error.Message, resp.Error.Type)
	}

	var text strings.Builder
	var toolCalls []ToolCall
	var blocks []Block
	ids := make(map[string]bool)
	incomplete := anthropicIncompleteReason(resp.StopReason)

	for _, rawContent := range resp.Content {
		var content struct {
			Type      string          `json:"type"`
			Text      string          `json:"text"`
			Thinking  string          `json:"thinking"`
			Signature string          `json:"signature"`
			ID        string          `json:"id"`
			Name      string          `json:"name"`
			Input     json.RawMessage `json:"input"`
		}
		if err := json.Unmarshal(rawContent, &content); err != nil {
			return Response{}, err
		}
		switch content.Type {
		case "text":
			text.WriteString(content.Text)
			blocks = append(blocks, TextBlock{Text: content.Text})
		case "thinking", "redacted_thinking":
			blocks = append(blocks, ReasoningBlock{
				Provider:  "anthropic",
				Type:      content.Type,
				Text:      content.Thinking,
				Signature: content.Signature,
				Raw:       append(json.RawMessage(nil), rawContent...),
			})
		case "tool_use":
			if incomplete != "" {
				continue
			}
			if resp.StopReason != "" && resp.StopReason != "tool_use" {
				return Response{}, fmt.Errorf("unexpected tool_use with stop reason %q", resp.StopReason)
			}
			if content.ID == "" || content.Name == "" || ids[content.ID] || len(content.Input) == 0 || content.Input[0] != '{' {
				return Response{}, fmt.Errorf("invalid tool_use id, name or input")
			}
			ids[content.ID] = true
			toolCalls = append(toolCalls, ToolCall{
				ID:   content.ID,
				Type: "function",
				Name: content.Name,
				Args: content.Input,
			})
			blocks = append(blocks, ToolUseBlock{
				ID:    content.ID,
				Type:  "function",
				Name:  content.Name,
				Input: content.Input,
			})
		}
	}

	return Response{
		Text: text.String(), ToolCalls: toolCalls, Blocks: blocks,
		IncompleteReason: incomplete, RefusalCategory: resp.StopDetails.Category,
	}, nil
}
