package core

import (
	"encoding/json"
	"strings"
)

// AdaptCustomToolBlocksForFunctionCompatibility rewrites custom tool-use
// history into ordinary function-call history for compatibility backends.
func AdaptCustomToolBlocksForFunctionCompatibility(messages []TypedMessage) []TypedMessage {
	if len(messages) == 0 {
		return messages
	}
	adapted := make([]TypedMessage, len(messages))
	for i, msg := range messages {
		adapted[i] = msg
		if len(msg.Blocks) == 0 {
			continue
		}
		blocks := make([]Block, len(msg.Blocks))
		for j, block := range msg.Blocks {
			switch b := block.(type) {
			case ToolUseBlock:
				blocks[j] = adaptCustomToolUseBlockForFunction(b)
			case ToolResultBlock:
				if b.Type == "custom" {
					b.Type = "function"
				}
				blocks[j] = b
			default:
				blocks[j] = block
			}
		}
		adapted[i].Blocks = blocks
	}
	return adapted
}

func adaptCustomToolUseBlockForFunction(block ToolUseBlock) ToolUseBlock {
	if block.Type != "custom" {
		return block
	}
	block.Type = "function"
	block.Input = WrapCustomToolInput(CustomToolRawInput(block.InputString, block.Input))
	block.InputString = ""
	return block
}

// ToOpenAITyped converts TypedMessage to strongly typed OpenAI format.
func ToOpenAITyped(messages []TypedMessage) []OpenAIMessage {
	result := make([]OpenAIMessage, 0, len(messages))

	for _, msg := range messages {
		openAIMsg := OpenAIMessage{
			Role: msg.Role,
		}

		switch msg.Role {
		case string(RoleAssistant):
			content, toolCalls := ConvertBlocksToOpenAIContentTyped(msg.Blocks)
			openAIMsg.Content = content
			openAIMsg.ToolCalls = toolCalls
			var reasoningContent, reasoning strings.Builder
			for _, block := range msg.Blocks {
				b, ok := block.(ReasoningBlock)
				if !ok || b.Provider != "openai" {
					continue
				}
				switch b.Type {
				case openAIChatReasoningType:
					reasoningContent.WriteString(b.Text)
				case openAIChatReasoningFieldType:
					reasoning.WriteString(b.Text)
				}
			}
			openAIMsg.ReasoningContent = reasoningContent.String()
			openAIMsg.Reasoning = reasoning.String()

		case string(RoleUser):
			var hasToolResults bool
			for _, block := range msg.Blocks {
				if _, ok := block.(ToolResultBlock); ok {
					hasToolResults = true
					break
				}
			}

			if hasToolResults {
				result = append(result, openAIToolResultsMessages(msg.Blocks)...)
				continue
			}

			content, _ := ConvertBlocksToOpenAIContentTyped(msg.Blocks)
			openAIMsg.Content = content

		default:
			for _, block := range msg.Blocks {
				if textBlock, ok := block.(TextBlock); ok {
					text := textBlock.Text
					openAIMsg.Content = OpenAIContentUnion{
						Text:     &text,
						Contents: nil,
					}
					break
				}
			}
		}

		result = append(result, openAIMsg)
	}

	return result
}

// FromOpenAITyped converts strongly typed OpenAI messages to TypedMessage.
func FromOpenAITyped(messages []OpenAIMessage) []TypedMessage {
	result := make([]TypedMessage, 0, len(messages))

	for _, msg := range messages {
		typed := TypedMessage{Role: msg.Role}

		switch msg.Role {
		case "tool":
			typed.Role = "user"
			var content string
			if msg.Content.Text != nil {
				content = *msg.Content.Text
			}
			typed.Blocks = []Block{
				ToolResultBlock{
					ToolUseID: msg.ToolCallID,
					Name:      msg.Name,
					Content:   content,
					IsError:   false,
				},
			}

		default:
			if msg.Role == "assistant" {
				if reasoning, ok := OpenAIChatReasoning(msg.ReasoningContent, msg.Reasoning); ok {
					typed.Blocks = append(typed.Blocks, reasoning)
				}
			}
			if msg.Content.Text != nil && *msg.Content.Text != "" {
				typed.Blocks = append(typed.Blocks, TextBlock{Text: *msg.Content.Text})
			} else if len(msg.Content.Contents) > 0 {
				for _, item := range msg.Content.Contents {
					switch item.Type {
					case "text":
						if item.Text != "" {
							typed.Blocks = append(typed.Blocks, TextBlock{Text: item.Text})
						}
					case openAIThinkingChunkType:
						if blocks, err := parseOpenAIChatContent(append(append([]byte{'['}, item.Raw...), ']')); err == nil {
							typed.Blocks = append(typed.Blocks, blocks...)
						}
					case "image_url":
						if item.ImageURL != nil {
							typed.Blocks = append(typed.Blocks, ImageBlock{
								URL:    item.ImageURL.URL,
								Detail: item.ImageURL.Detail,
							})
						}
					case "input_audio":
						if item.InputAudio != nil {
							audioBlock := AudioBlock{
								ID:       item.InputAudio.ID,
								Data:     item.InputAudio.Data,
								Format:   item.InputAudio.Format,
								URL:      item.InputAudio.URL,
								Duration: item.InputAudio.Duration,
							}
							if audioBlock.ID != "" || audioBlock.Data != "" || audioBlock.URL != "" {
								typed.Blocks = append(typed.Blocks, audioBlock)
							}
						}
					case "file":
						if item.File != nil && item.File.FileID != "" {
							typed.Blocks = append(typed.Blocks, FileBlock{FileID: item.File.FileID})
						}
					}
				}
			}

			for _, tc := range msg.ToolCalls {
				if tc.Type == "custom" {
					name := ""
					input := ""
					if tc.Custom != nil {
						name = tc.Custom.Name
						input = tc.Custom.Input
					}
					typed.Blocks = append(typed.Blocks, ToolUseBlock{
						ID:          tc.ID,
						Type:        "custom",
						Name:        name,
						Input:       jsonStringRawMessage(input),
						InputString: input,
					})
					continue
				}
				typed.Blocks = append(typed.Blocks, ToolUseBlock{
					ID:    tc.ID,
					Type:  "function",
					Name:  tc.Function.Name,
					Input: json.RawMessage(tc.Function.Arguments),
				})
			}
		}

		result = append(result, typed)
	}

	return result
}

// openAIToolResultsMessages renders the tool-results user message for Chat
// Completions, whose tool message carries text alone. Each result becomes a
// tool message in order. What the results carry beyond text follows in one
// user message after them: the images of every result as image_url parts,
// then each trailing text block as a text part. A round without images keeps
// the shape every existing request had, a plain user message per text block,
// so nothing changes on the wire for a plain command round.
func openAIToolResultsMessages(blocks []Block) []OpenAIMessage {
	messages := make([]OpenAIMessage, 0, len(blocks))
	var images []OpenAIContent
	var texts []string
	for _, block := range blocks {
		switch b := block.(type) {
		case ToolResultBlock:
			content := b.Content
			messages = append(messages, OpenAIMessage{
				Role:       "tool",
				ToolCallID: b.ToolUseID,
				Content: OpenAIContentUnion{
					Text:     &content,
					Contents: nil,
				},
			})
			for _, image := range b.Images {
				images = append(images, openAIImagePart(image))
			}
		case TextBlock:
			texts = append(texts, b.Text)
		}
	}

	if len(images) == 0 {
		for _, text := range texts {
			text := text
			messages = append(messages, OpenAIMessage{
				Role: "user",
				Content: OpenAIContentUnion{
					Text:     &text,
					Contents: nil,
				},
			})
		}
		return messages
	}

	parts := images
	for _, text := range texts {
		parts = append(parts, OpenAIContent{Type: "text", Text: text})
	}
	return append(messages, OpenAIMessage{
		Role:    "user",
		Content: OpenAIContentUnion{Contents: parts},
	})
}

// openAIImagePart renders one image as a Chat Completions image_url part.
func openAIImagePart(image ImageBlock) OpenAIContent {
	part := OpenAIContent{
		Type: "image_url",
		ImageURL: &OpenAIImageURL{
			URL: image.URL,
		},
	}
	if image.Detail != "" {
		part.ImageURL.Detail = image.Detail
	}
	return part
}

// MarshalOpenAIMessagesForRequest converts typed OpenAI messages to []interface{} for request bodies.
func MarshalOpenAIMessagesForRequest(messages []OpenAIMessage) []interface{} {
	result := make([]interface{}, 0, len(messages))
	for _, msg := range messages {
		msgMap := map[string]interface{}{
			"role": msg.Role,
		}

		if len(msg.Content.Contents) > 0 {
			contentArray := make([]interface{}, len(msg.Content.Contents))
			for i, c := range msg.Content.Contents {
				contentArray[i] = c.ToMap()
			}
			msgMap["content"] = contentArray
		} else if msg.Content.Text != nil && *msg.Content.Text != "" {
			msgMap["content"] = *msg.Content.Text
		} else if len(msg.ToolCalls) == 0 {
			// OpenAI requires content on every message that carries no
			// tool_calls, so a command that exits without output must still
			// render its tool result as an empty string rather than no key.
			msgMap["content"] = ""
		}

		if len(msg.ToolCalls) > 0 {
			msgMap["tool_calls"] = msg.ToolCalls
		}
		if msg.Role == "assistant" && msg.ReasoningContent != "" {
			msgMap["reasoning_content"] = msg.ReasoningContent
		}
		if msg.Role == "assistant" && msg.Reasoning != "" {
			msgMap["reasoning"] = msg.Reasoning
		}
		if msg.ToolCallID != "" {
			msgMap["tool_call_id"] = msg.ToolCallID
		}
		result = append(result, msgMap)
	}
	return result
}

// ConvertBlocksToOpenAIContentTyped converts blocks to strongly typed OpenAI content and tool calls.
func ConvertBlocksToOpenAIContentTyped(blocks []Block) (OpenAIContentUnion, []OpenAIToolCall) {
	var union OpenAIContentUnion
	var toolCalls []OpenAIToolCall
	var parts []OpenAIContent
	var textBuilder strings.Builder
	var afterSettings bool
	hasNonText := false
	// A Gemini thought signature block stands in front of the call it was
	// sent with, as responseBlocksFromParts writes it, and goes back with
	// that call. One in front of text belongs to the text, which has no
	// place for it here.
	pendingSignature := ""

	for _, block := range blocks {
		switch v := block.(type) {
		case TextBlock:
			pendingSignature = ""
			// Chat flattens adjacent text. Keep run settings apart from the
			// question whether they precede it or follow it on a retry.
			if textBuilder.Len() != 0 && (afterSettings || v.Host == "run") {
				textBuilder.WriteByte('\n')
			}
			textBuilder.WriteString(v.Text)
			afterSettings = v.Host == "run"
			parts = append(parts, OpenAIContent{
				Type: "text",
				Text: v.Text,
			})

		case ReasoningBlock:
			if v.Provider == "openai" && v.Type == openAIThinkingChunkType {
				hasNonText = true
				parts = append(parts, openAIThinkingContent(v))
			}
			if v.Provider == "google" && v.Type == "thought_signature" {
				pendingSignature = v.Signature
			}

		case ImageBlock:
			hasNonText = true
			parts = append(parts, openAIImagePart(v))

		case AudioBlock:
			hasNonText = true
			audioPart := OpenAIContent{
				Type: "input_audio",
			}
			inputAudio := &AudioData{}

			if v.Data != "" {
				inputAudio.Data = v.Data
				if v.Format != "" {
					inputAudio.Format = v.Format
				} else {
					inputAudio.Format = "wav"
				}
			} else if v.ID != "" {
				inputAudio.ID = v.ID
			}

			if inputAudio.Data != "" || inputAudio.ID != "" {
				audioPart.InputAudio = inputAudio
				parts = append(parts, audioPart)
			}

		case FileBlock:
			hasNonText = true
			parts = append(parts, OpenAIContent{
				Type: "file",
				File: &FileData{
					FileID: v.FileID,
				},
			})

		case ToolUseBlock:
			if v.Type == "custom" {
				input := v.InputString
				if input == "" {
					input = rawJSONStringValue(v.Input)
				}
				toolCall := OpenAIToolCall{
					ID:   v.ID,
					Type: "custom",
					Custom: &OpenAICustomCall{
						Name:  v.Name,
						Input: input,
					},
				}
				toolCalls = append(toolCalls, toolCall)
				pendingSignature = ""
				continue
			}
			toolCall := OpenAIToolCall{
				ID:   v.ID,
				Type: "function",
				Function: OpenAIFunctionCall{
					Name: v.Name,
				},
			}
			if len(v.Input) > 0 {
				toolCall.Function.Arguments = string(v.Input)
			}
			if pendingSignature != "" {
				toolCall.ExtraContent = &OpenAIToolCallExtraContent{Google: &OpenAIGoogleExtraContent{ThoughtSignature: pendingSignature}}
				pendingSignature = ""
			}
			toolCalls = append(toolCalls, toolCall)

		case ToolResultBlock:
			continue
		}
	}

	if hasNonText {
		union.Contents = parts
		return union, toolCalls
	}

	if textBuilder.Len() > 0 {
		text := textBuilder.String()
		union.Text = &text
	}
	return union, toolCalls
}

func jsonStringRawMessage(value string) json.RawMessage {
	data, err := json.Marshal(value)
	if err != nil {
		return json.RawMessage(`""`)
	}
	return data
}

func rawJSONStringValue(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var text string
	if err := json.Unmarshal(raw, &text); err == nil {
		return text
	}
	return string(raw)
}
