package proxy

import (
	"context"
	"encoding/json"
	"lmtools/internal/core"
	"strings"
)

// OpenAIStreamConverter converts from various provider formats to OpenAI streaming format.
type OpenAIStreamConverter struct {
	writer           *OpenAIStreamWriter
	currentToolIndex int
	pendingInput     map[int]string
	accumulatedText  string
	hasStarted       bool
	ctx              context.Context
	lastFinishReason string
	lastUsage        *OpenAIUsage
	anthropicUsage   *AnthropicUsage
}

// NewOpenAIStreamConverter creates a new converter.
func NewOpenAIStreamConverter(writer *OpenAIStreamWriter, ctx context.Context) *OpenAIStreamConverter {
	return &OpenAIStreamConverter{
		writer:       writer,
		pendingInput: make(map[int]string),
		ctx:          ctx,
	}
}

func (c *OpenAIStreamConverter) ensureTextStart() error {
	if c.hasStarted {
		return nil
	}
	if err := c.writer.WriteInitialAssistantTextDelta(); err != nil {
		return err
	}
	c.hasStarted = true
	return nil
}

func (c *OpenAIStreamConverter) writeToolCallStart(index int, toolCall *ToolCallDelta) error {
	if !c.hasStarted {
		if err := c.writer.WriteInitialAssistantToolCallDelta(index, toolCall.ID, toolCall.Function.Name); err != nil {
			return err
		}
		c.hasStarted = true
		return nil
	}
	return c.writer.WriteToolCallDelta(index, toolCall, nil, nil)
}

func (c *OpenAIStreamConverter) writeArguments(index int, arguments string) error {
	delta := &ToolCallDelta{Index: index, Function: &FunctionCallDelta{Arguments: arguments}}
	return c.writer.WriteToolCallDelta(index, delta, nil, nil)
}

// HandleAnthropicEvent processes an Anthropic streaming event and converts to OpenAI format.
func (c *OpenAIStreamConverter) HandleAnthropicEvent(eventType string, data json.RawMessage) error {
	switch eventType {
	case EventMessageStart:
		var event MessageStartEvent
		if err := json.Unmarshal(data, &event); err != nil {
			return err
		}
		c.anthropicUsage = event.Message.Usage

	case EventContentBlockStart:
		var event struct {
			Index int
			Block struct {
				Type, ID, Name string
				Input          json.RawMessage
			} `json:"content_block"`
		}
		if err := json.Unmarshal(data, &event); err != nil {
			return err
		}

		if event.Block.Type == "tool_use" {
			toolCall := &ToolCallDelta{
				Index: event.Index,
				ID:    event.Block.ID,
				Type:  "function",
				Function: &FunctionCallDelta{
					Name:      event.Block.Name,
					Arguments: "",
				},
			}
			// The opening input is usually {}. Send it only if the
			// stream never supplies arguments for this call.
			input := string(event.Block.Input)
			if input == "" {
				input = "{}"
			}
			c.pendingInput[event.Index] = input

			if err := c.writeToolCallStart(event.Index, toolCall); err != nil {
				return err
			}
		}

	case EventContentBlockDelta:
		var event ContentBlockDeltaEvent
		if err := json.Unmarshal(data, &event); err != nil {
			return err
		}

		switch event.Delta.Type {
		case "text_delta":
			if err := c.ensureTextStart(); err != nil {
				return err
			}
			if err := c.writer.WriteContent(event.Delta.Text); err != nil {
				return err
			}
			c.accumulatedText += event.Delta.Text

		case "input_json_delta":
			if _, ok := c.pendingInput[event.Index]; ok && event.Delta.PartialJSON != nil {
				arg := *event.Delta.PartialJSON
				if strings.TrimSpace(arg) != "" {
					c.pendingInput[event.Index] = ""
				}
				return c.writeArguments(event.Index, arg)
			}
		}

	case EventContentBlockStop:
		var event ContentBlockStopEvent
		if err := json.Unmarshal(data, &event); err != nil {
			return err
		}
		input := c.pendingInput[event.Index]
		delete(c.pendingInput, event.Index)
		if input != "" {
			return c.writeArguments(event.Index, input)
		}

	case EventMessageDelta:
		// Reuse the opening usage for counts omitted from this delta.
		event := MessageDeltaEvent{Usage: c.anthropicUsage}
		if err := json.Unmarshal(data, &event); err != nil {
			return err
		}

		if event.Delta.StopReason != "" {
			c.lastFinishReason = MapStopReasonToOpenAIFinishReason(event.Delta.StopReason)
		}
		c.anthropicUsage = event.Usage

	case EventMessageStop:
		finish := c.lastFinishReason
		if finish == "" {
			finish = "stop"
		}
		if !c.hasStarted {
			if err := c.ensureTextStart(); err != nil {
				return err
			}
		}
		return c.writer.WriteFinish(finish, AnthropicUsageToOpenAI(c.anthropicUsage))

	case EventError:
		var event ErrorEvent
		if err := json.Unmarshal(data, &event); err != nil {
			return err
		}
		return c.writer.WriteError(event.Error.Type, event.Error.Message)

	case EventPing:
		return nil
	}

	return nil
}

// HandleGoogleChunk processes a parsed Google streaming chunk and converts it to OpenAI format.
func (c *OpenAIStreamConverter) HandleGoogleChunk(chunk core.ParsedGoogleStreamChunk) error {
	if chunk.Usage.InputTokens != nil || chunk.Usage.OutputTokens != nil || chunk.Usage.TotalTokens != nil {
		c.lastUsage = parsedUsageToOpenAIUsage(chunk.Usage)
	}

	for _, text := range chunk.TextParts {
		if text == "" {
			continue
		}
		if err := c.ensureTextStart(); err != nil {
			return err
		}
		if err := c.writer.WriteContent(text); err != nil {
			return err
		}
	}

	for _, functionCall := range chunk.FunctionCalls {
		toolID := functionCall.ID
		if toolID == "" {
			toolID = generateUUID("call_")
		}
		args := string(functionCall.Args)

		toolCall := &ToolCallDelta{
			Index: c.currentToolIndex,
			ID:    toolID,
			Type:  "function",
			Function: &FunctionCallDelta{
				Name:      functionCall.Name,
				Arguments: "",
			},
		}

		if err := c.writeToolCallStart(c.currentToolIndex, toolCall); err != nil {
			return err
		}
		if args != "" {
			if err := c.writeArguments(c.currentToolIndex, args); err != nil {
				return err
			}
		}
		c.currentToolIndex++
	}

	if reason := googleStopReason(chunk.FinishReason, chunk.RefusalCategory, c.currentToolIndex > 0); reason != "" {
		mapped := MapStopReasonToOpenAIFinishReason(reason)
		if !c.hasStarted {
			if err := c.ensureTextStart(); err != nil {
				return err
			}
		}
		return c.writer.WriteFinish(mapped, c.lastUsage)
	}

	return nil
}

func parsedUsageToOpenAIUsage(usage core.ParsedStreamUsage) *OpenAIUsage {
	result := &OpenAIUsage{}
	if usage.InputTokens != nil {
		result.PromptTokens = *usage.InputTokens
	}
	if usage.OutputTokens != nil {
		result.CompletionTokens = *usage.OutputTokens
	}
	if usage.TotalTokens != nil {
		result.TotalTokens = *usage.TotalTokens
	} else {
		result.TotalTokens = result.PromptTokens + result.CompletionTokens
	}
	return result
}

// HandleArgoText processes plain text from Argo and converts to OpenAI format.
func (c *OpenAIStreamConverter) HandleArgoText(text string) error {
	if err := c.ensureTextStart(); err != nil {
		return err
	}
	return c.writer.WriteContent(text)
}

// FinishStream sends the completion sequence with optional usage information.
func (c *OpenAIStreamConverter) FinishStream(finishReason string, usage *OpenAIUsage) error {
	if !c.hasStarted {
		if err := c.ensureTextStart(); err != nil {
			return err
		}
	}
	return c.writer.WriteFinish(finishReason, usage)
}
