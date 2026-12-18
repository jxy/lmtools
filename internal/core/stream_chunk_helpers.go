package core

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
)

// ParsedStreamUsage captures token counts when providers include them in stream chunks.
type ParsedStreamUsage struct {
	InputDetails *OpenAIInputDetails
	InputTokens  *int
	OutputTokens *int
	TotalTokens  *int
}

// ParsedOpenAIStreamToolCall captures a single streamed OpenAI tool-call delta.
type ParsedOpenAIStreamToolCall struct {
	ChoiceIndex int
	Index       int
	ID          string
	Type        string
	Name        string
	Arguments   string
	Input       string
	// ThoughtSignature is the Gemini thought signature that came with the
	// call in extra_content.
	ThoughtSignature string
}

type ParsedOpenAIStreamChoice struct {
	Blocks           []Block
	Index            int
	FinishReason     string
	Content          string
	ReasoningContent string
	Reasoning        string
	ToolCalls        []ParsedOpenAIStreamToolCall
}

// ParsedOpenAIStreamChunk is the normalized shape of an OpenAI stream chunk.
type ParsedOpenAIStreamChunk struct {
	Usage   ParsedStreamUsage
	Choices []ParsedOpenAIStreamChoice
}

// ParseOpenAIStreamErrorChunk detects OpenAI-compatible SSE error payloads,
// the ALCF gateway's refusal chunk among them.
func ParseOpenAIStreamErrorChunk(data []byte) error {
	if err := alcfGatewayStreamError(data); err != nil {
		return err
	}
	var envelope struct {
		Error json.RawMessage `json:"error"`
	}
	if err := json.Unmarshal(data, &envelope); err != nil {
		return nil
	}
	if len(envelope.Error) == 0 || bytes.Equal(envelope.Error, []byte("null")) {
		return nil
	}
	return newFatalStreamError(fmt.Errorf("upstream stream error: %s", formatOpenAIStreamError(envelope.Error)))
}

// alcfGatewayErrorChunkID is the ID the ALCF inference gateway gives the one
// chunk it sends when the model's server refuses a streamed request. The chunk
// carries the error as its content, after "[ERROR]", and finishes with "stop",
// on Chat and Responses streams alike, so it reads as an answer.
const alcfGatewayErrorChunkID = "chatcmpl-api-error"

// alcfGatewayStreamError returns the error such a chunk reports, or nil for
// any other event.
func alcfGatewayStreamError(data []byte) error {
	message, ok := ALCFGatewayRefusal(data)
	if !ok {
		return nil
	}
	return newFatalStreamError(fmt.Errorf("upstream stream error: %s", message))
}

// ALCFGatewayRefusal reports whether a stream event is the ALCF gateway's
// refusal chunk, and returns the refusal without its "[ERROR]" marker.
func ALCFGatewayRefusal(data []byte) (string, bool) {
	if !bytes.Contains(data, []byte(alcfGatewayErrorChunkID)) {
		return "", false
	}
	var chunk struct {
		ID      string `json:"id"`
		Choices []struct {
			Delta struct {
				Content string `json:"content"`
			} `json:"delta"`
		} `json:"choices"`
	}
	if json.Unmarshal(data, &chunk) != nil || chunk.ID != alcfGatewayErrorChunkID {
		return "", false
	}
	var content strings.Builder
	for _, choice := range chunk.Choices {
		content.WriteString(choice.Delta.Content)
	}
	message, ok := strings.CutPrefix(strings.TrimSpace(content.String()), "[ERROR]")
	if !ok {
		return "", false
	}
	return strings.TrimSpace(message), true
}

func formatOpenAIStreamError(raw json.RawMessage) string {
	var details struct {
		Message string `json:"message"`
		Type    string `json:"type"`
		Code    string `json:"code"`
	}
	if err := json.Unmarshal(raw, &details); err == nil {
		message := strings.TrimSpace(details.Message)
		var fields []string
		if details.Type != "" {
			fields = append(fields, "type: "+details.Type)
		}
		if details.Code != "" {
			fields = append(fields, "code: "+details.Code)
		}
		if message != "" && len(fields) > 0 {
			return message + " (" + strings.Join(fields, ", ") + ")"
		}
		if message != "" {
			return message
		}
		if len(fields) > 0 {
			return strings.Join(fields, ", ")
		}
	}
	var message string
	if err := json.Unmarshal(raw, &message); err == nil && strings.TrimSpace(message) != "" {
		return strings.TrimSpace(message)
	}
	var compacted bytes.Buffer
	if err := json.Compact(&compacted, raw); err == nil && compacted.Len() > 0 {
		return compacted.String()
	}
	return "unknown upstream error"
}

// ParseOpenAIStreamChunk decodes the common fields used by both core and proxy stream parsers.
func ParseOpenAIStreamChunk(data []byte) (ParsedOpenAIStreamChunk, error) {
	if err := ParseOpenAIStreamErrorChunk(data); err != nil {
		return ParsedOpenAIStreamChunk{}, err
	}

	var raw struct {
		Usage struct {
			PromptTokens        *int                `json:"prompt_tokens"`
			PromptTokensDetails *OpenAIInputDetails `json:"prompt_tokens_details"`
			CompletionTokens    *int                `json:"completion_tokens"`
			TotalTokens         *int                `json:"total_tokens"`
		} `json:"usage"`
		Choices []struct {
			Index        int    `json:"index"`
			FinishReason string `json:"finish_reason"`
			Delta        struct {
				Content          json.RawMessage `json:"content"`
				Refusal          string          `json:"refusal"`
				ReasoningContent string          `json:"reasoning_content"`
				Reasoning        string          `json:"reasoning"`
				ToolCalls        []struct {
					Index    int    `json:"index"`
					ID       string `json:"id"`
					Type     string `json:"type"`
					Function *struct {
						Name      string `json:"name"`
						Arguments string `json:"arguments"`
					} `json:"function"`
					Custom *struct {
						Name  string `json:"name"`
						Input string `json:"input"`
					} `json:"custom"`
					ExtraContent *OpenAIToolCallExtraContent `json:"extra_content"`
				} `json:"tool_calls"`
			} `json:"delta"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return ParsedOpenAIStreamChunk{}, err
	}

	parsed := ParsedOpenAIStreamChunk{
		Usage: ParsedStreamUsage{
			InputTokens:  raw.Usage.PromptTokens,
			InputDetails: raw.Usage.PromptTokensDetails,
			OutputTokens: raw.Usage.CompletionTokens,
			TotalTokens:  raw.Usage.TotalTokens,
		},
	}
	if len(raw.Choices) == 0 {
		return parsed, nil
	}

	parsed.Choices = make([]ParsedOpenAIStreamChoice, 0, len(raw.Choices))
	for _, rawChoice := range raw.Choices {
		blocks, err := parseOpenAIChatReply(rawChoice.Delta.Content, rawChoice.Delta.Refusal)
		if err != nil {
			return ParsedOpenAIStreamChunk{}, err
		}
		choice := ParsedOpenAIStreamChoice{
			Index:            rawChoice.Index,
			FinishReason:     rawChoice.FinishReason,
			Content:          openAIChatContentText(blocks),
			Blocks:           blocks,
			ReasoningContent: rawChoice.Delta.ReasoningContent,
			Reasoning:        rawChoice.Delta.Reasoning,
		}
		if len(rawChoice.Delta.ToolCalls) > 0 {
			choice.ToolCalls = make([]ParsedOpenAIStreamToolCall, 0, len(rawChoice.Delta.ToolCalls))
			for _, toolCall := range rawChoice.Delta.ToolCalls {
				toolType := toolCall.Type
				if toolType == "" {
					switch {
					case toolCall.Custom != nil:
						toolType = "custom"
					case toolCall.Function != nil:
						toolType = "function"
					}
				}
				name := ""
				arguments := ""
				if toolCall.Function != nil {
					name = toolCall.Function.Name
					arguments = toolCall.Function.Arguments
				}
				input := ""
				if toolType == "custom" && toolCall.Custom != nil {
					name = toolCall.Custom.Name
					input = toolCall.Custom.Input
				}
				choice.ToolCalls = append(choice.ToolCalls, ParsedOpenAIStreamToolCall{
					ChoiceIndex:      rawChoice.Index,
					Index:            toolCall.Index,
					ID:               toolCall.ID,
					Type:             toolType,
					Name:             name,
					Arguments:        arguments,
					Input:            input,
					ThoughtSignature: openAIToolCallThoughtSignature(toolCall.ExtraContent),
				})
			}
		}
		parsed.Choices = append(parsed.Choices, choice)
	}

	return parsed, nil
}

// ParsedGoogleFunctionCall captures a normalized Google streamed function call.
type ParsedGoogleFunctionCall struct {
	ID               string
	Name             string
	Args             json.RawMessage
	ThoughtSignature string
}

// ParsedGoogleStreamChunk is the normalized shape of a Google stream chunk.
type ParsedGoogleStreamChunk struct {
	RefusalCategory          string
	Usage                    ParsedStreamUsage
	FinishReason             string
	TextParts                []string
	LastTextThoughtSignature string
	FunctionCalls            []ParsedGoogleFunctionCall
}

// ParseGoogleStreamChunk decodes the common fields used by both core and proxy stream parsers.
func ParseGoogleStreamChunk(data []byte) (ParsedGoogleStreamChunk, error) {
	var raw struct {
		UsageMetadata struct {
			PromptTokenCount     *int `json:"promptTokenCount"`
			CandidatesTokenCount *int `json:"candidatesTokenCount"`
			TotalTokenCount      *int `json:"totalTokenCount"`
		} `json:"usageMetadata"`
		PromptFeedback googleFeedback `json:"promptFeedback"`
		Candidates     []struct {
			googleFeedback
			Content struct {
				Parts []struct {
					Text             string `json:"text"`
					ThoughtSignature string `json:"thoughtSignature"`
					FunctionCall     *struct {
						ID   string          `json:"id,omitempty"`
						Name string          `json:"name"`
						Args json.RawMessage `json:"args"`
					} `json:"functionCall"`
				} `json:"parts"`
			} `json:"content"`
		} `json:"candidates"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return ParsedGoogleStreamChunk{}, err
	}

	parsed := ParsedGoogleStreamChunk{
		Usage: ParsedStreamUsage{
			InputTokens:  raw.UsageMetadata.PromptTokenCount,
			OutputTokens: raw.UsageMetadata.CandidatesTokenCount,
			TotalTokens:  raw.UsageMetadata.TotalTokenCount,
		},
	}
	parsed.RefusalCategory = raw.PromptFeedback.blockCategory()
	if len(raw.Candidates) == 0 || parsed.RefusalCategory != "" {
		return parsed, nil
	}

	candidate := raw.Candidates[0]
	parsed.FinishReason = candidate.FinishReason
	parsed.RefusalCategory = candidate.blockCategory()
	if len(candidate.Content.Parts) == 0 {
		return parsed, nil
	}

	parsed.TextParts = make([]string, 0, len(candidate.Content.Parts))
	parsed.FunctionCalls = make([]ParsedGoogleFunctionCall, 0, len(candidate.Content.Parts))
	for _, part := range candidate.Content.Parts {
		if part.Text != "" {
			parsed.TextParts = append(parsed.TextParts, part.Text)
		}
		if part.ThoughtSignature != "" && part.FunctionCall == nil {
			parsed.LastTextThoughtSignature = part.ThoughtSignature
		}
		if part.FunctionCall != nil {
			parsed.FunctionCalls = append(parsed.FunctionCalls, ParsedGoogleFunctionCall{
				ID:               part.FunctionCall.ID,
				Name:             part.FunctionCall.Name,
				Args:             part.FunctionCall.Args,
				ThoughtSignature: part.ThoughtSignature,
			})
		}
	}

	return parsed, nil
}
