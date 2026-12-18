package core

import (
	"encoding/json"
	"fmt"
	"strings"
)

func streamFieldValue(line, field string) (string, bool) {
	prefix := field + ":"
	if !strings.HasPrefix(line, prefix) {
		return "", false
	}
	value := strings.TrimPrefix(line, prefix)
	value = strings.TrimPrefix(value, " ")
	return value, true
}

// StreamState defines the interface for provider-specific stream parsers
type StreamState interface {
	// ParseLine processes a single line from the stream and returns:
	// - content: any text content to display
	// - calls: any completed tool calls
	// - done: whether the stream is complete
	// - err: any parsing error
	ParseLine(line string) (content string, calls []ToolCall, done bool, err error)
}

type responseStreamEventSource interface {
	drainResponseStreamEvents() []ResponseStreamEvent
}

// The return value reports whether the source emitted text itself, in order
// with reasoning. Callers still accumulate ParseLine's text but must not print
// it twice.
func emitPendingResponseStreamEvents(state StreamState, output ResponseOutput) (emittedText bool) {
	source, ok := state.(responseStreamEventSource)
	if !ok {
		return
	}
	for _, event := range source.drainResponseStreamEvents() {
		output.HandleStreamEvent(event)
		emittedText = emittedText || event.Type == ResponseStreamTextDelta
	}
	return emittedText
}

// AnthropicStreamState tracks event type and tool accumulation for Anthropic streams
type AnthropicStreamState struct {
	currentEvent     string
	currentBlockType string
	currentBlockID   string
	currentToolName  string
	currentText      strings.Builder
	currentThinking  strings.Builder
	currentSignature strings.Builder
	currentData      string
	partialInput     strings.Builder
	startInput       json.RawMessage
	blockIndex       int
	started          bool
	damagedText      bool
	toolIDs          map[string]bool
	stopReason       string
	stopDetails      anthropicStopDetails
	terminal         bool
	failed           bool
	pending          []ToolCall
	blocks           []Block
	streamEvents     []ResponseStreamEvent
	usage            *Usage
	model            string
}

func (s *AnthropicStreamState) invalid(detail string) (string, []ToolCall, bool, error) {
	s.failed = true
	s.pending = nil
	return "", nil, false, newFatalStreamError(fmt.Errorf("invalid Messages stream: %s", detail))
}

// Reject a whole batch if even one tool was interrupted. A block stop is
// provisional until the provider finishes the message.
func (s *AnthropicStreamState) IncompleteReason() string {
	switch {
	case s.failed:
		return "invalid_stream"
	case !s.terminal:
		return "stream_interrupted"
	}
	return anthropicIncompleteReason(s.stopReason)
}

// A Messages event can have both an SSE name and a JSON type. Read them
// together so a malformed event cannot silently close a different block.
type anthropicStreamEvent struct {
	Type         string          `json:"type"`
	Index        *int            `json:"index"`
	Error        json.RawMessage `json:"error"`
	ContentBlock struct {
		Input     json.RawMessage `json:"input"`
		Type      string          `json:"type"`
		ID        string          `json:"id"`
		Name      string          `json:"name"`
		Text      string          `json:"text"`
		Thinking  string          `json:"thinking"`
		Signature string          `json:"signature"`
		Data      string          `json:"data"`
	} `json:"content_block"`
	Delta struct {
		Type        string               `json:"type"`
		Text        string               `json:"text"`
		Thinking    string               `json:"thinking"`
		Signature   string               `json:"signature"`
		PartialJSON *string              `json:"partial_json"`
		Reason      string               `json:"stop_reason"`
		Details     anthropicStopDetails `json:"stop_details"`
	} `json:"delta"`
}

// ParseLine implements StreamState for Anthropic SSE format.
func (s *AnthropicStreamState) ParseLine(line string) (string, []ToolCall, bool, error) {
	if s.terminal || s.failed {
		return "", nil, true, nil
	}
	if event, ok := streamFieldValue(line, "event"); ok {
		s.currentEvent = event
		return "", nil, false, nil
	}
	data, ok := streamFieldValue(line, "data")
	if !ok {
		return "", nil, false, nil
	}
	name := s.currentEvent
	s.currentEvent = ""
	raw := []byte(data)
	if err := alcfGatewayStreamError(raw); err != nil {
		return "", nil, false, err
	}
	var evt anthropicStreamEvent
	if err := json.Unmarshal(raw, &evt); err != nil {
		// Keep the existing text recovery behavior, but never authorize a
		// tool in a damaged response.
		if s.currentBlockType == "text" && len(s.pending) == 0 && name != "error" {
			s.damagedText = true
			return "", nil, false, nil
		}
		return s.invalid("malformed event")
	}
	if name == "" {
		name = evt.Type
	}
	if evt.Type != "" && evt.Type != name {
		return s.invalid("event name and type disagree")
	}
	if len(evt.Error) > 0 && string(evt.Error) != "null" {
		return s.invalid("provider error: " + formatOpenAIStreamError(evt.Error))
	}
	switch name {
	case "error":
		return s.invalid("provider error")
	case "message_start", "message_delta":
		if name == "message_start" {
			if s.started || s.currentBlockType != "" || s.blockIndex != 0 || s.stopReason != "" {
				return s.invalid("out of order message_start")
			}
			s.started = true
		} else {
			if s.currentBlockType != "" {
				return s.invalid("message_delta before block stop")
			}
			if reason := evt.Delta.Reason; reason != "" {
				if s.stopReason != "" && reason != s.stopReason {
					return s.invalid("conflicting stop reasons")
				}
				s.stopReason = reason
			}
			if evt.Delta.Details.Category != "" {
				s.stopDetails = evt.Delta.Details
			}
		}
		// message_start reports input tokens under message.usage;
		// message_delta reports the final output tokens (and, on newer
		// backends, restates the input) under a top-level usage. Merge so
		// each event contributes the counts it carries.
		counts := UsageFromPayload(raw)
		s.usage = s.usage.MergedWith(counts)
		if counts != nil && counts.OutputTokens != nil {
			s.usage.Partial = name == "message_start"
		}
		if s.model == "" {
			s.model = ModelFromPayload(raw)
		}

	case "content_block_start":
		if s.currentBlockType != "" || s.stopReason != "" || evt.Index == nil || *evt.Index != s.blockIndex || evt.ContentBlock.Type == "" {
			return s.invalid("out of order or malformed content_block_start")
		}
		s.currentBlockType = evt.ContentBlock.Type
		s.currentBlockID = evt.ContentBlock.ID
		s.currentText.WriteString(evt.ContentBlock.Text)
		s.currentThinking.WriteString(evt.ContentBlock.Thinking)
		s.currentSignature.WriteString(evt.ContentBlock.Signature)
		s.currentData = evt.ContentBlock.Data
		if s.currentBlockType == "text" && s.currentText.Len() != 0 {
			return s.currentText.String(), nil, false, nil
		}
		if evt.ContentBlock.Type == "tool_use" {
			s.currentToolName = evt.ContentBlock.Name
			if s.currentBlockID == "" || s.currentToolName == "" {
				return s.invalid("tool_use missing index, id or name")
			}
			if s.damagedText || s.toolIDs[s.currentBlockID] {
				return s.invalid("damaged message or duplicate tool id")
			}
			if s.toolIDs == nil {
				s.toolIDs = make(map[string]bool)
			}
			s.toolIDs[s.currentBlockID] = true
			if raw := evt.ContentBlock.Input; len(raw) != 0 {
				var fields map[string]json.RawMessage
				if json.Unmarshal(raw, &fields) != nil || fields == nil {
					return s.invalid("tool input must be an object")
				}
				if len(fields) != 0 {
					s.startInput = raw
				}
			}
			s.streamEvents = append(s.streamEvents, ResponseStreamEvent{
				Type: ResponseStreamToolCallStart,
				Text: evt.ContentBlock.Name,
			})
		}
		if evt.ContentBlock.Type == "thinking" || evt.ContentBlock.Type == "redacted_thinking" {
			s.streamEvents = append(s.streamEvents, ResponseStreamEvent{
				Type:          ResponseStreamReasoningStart,
				ReasoningType: evt.ContentBlock.Type,
			})
			if evt.ContentBlock.Thinking != "" {
				s.streamEvents = append(s.streamEvents, ResponseStreamEvent{
					Type:          ResponseStreamReasoningDelta,
					Text:          evt.ContentBlock.Thinking,
					ReasoningType: evt.ContentBlock.Type,
				})
			}
		}

	case "content_block_delta":
		if s.currentBlockType == "" || evt.Index == nil || *evt.Index != s.blockIndex {
			return s.invalid("delta outside its content block")
		}
		delta := evt.Delta
		switch s.currentBlockType {
		case "text":
			if delta.Type == "text_delta" {
				s.currentText.WriteString(delta.Text)
				return delta.Text, nil, false, nil
			}
		case "thinking", "redacted_thinking":
			switch delta.Type {
			case "thinking_delta":
				s.currentThinking.WriteString(delta.Thinking)
				if delta.Thinking != "" {
					s.streamEvents = append(s.streamEvents, ResponseStreamEvent{
						Type: ResponseStreamReasoningDelta, ReasoningType: s.currentBlockType, Text: delta.Thinking,
					})
				}
			case "signature_delta":
				s.currentSignature.WriteString(delta.Signature)
			}
		case "tool_use":
			if delta.Type != "input_json_delta" || delta.PartialJSON == nil {
				return s.invalid("malformed tool argument delta")
			}
			s.partialInput.WriteString(*delta.PartialJSON)
		}

	case "content_block_stop":
		if s.currentBlockType == "" || evt.Index == nil || *evt.Index != s.blockIndex {
			return s.invalid("mismatched content block stop")
		}
		s.blockIndex++
		stoppedBlockType := s.currentBlockType
		switch s.currentBlockType {
		case "text":
			if s.currentText.Len() != 0 {
				s.blocks = append(s.blocks, TextBlock{Text: s.currentText.String()})
			}
		case "thinking":
			if s.currentThinking.Len() != 0 || s.currentSignature.Len() != 0 {
				raw, _ := json.Marshal(map[string]interface{}{
					"type":      "thinking",
					"thinking":  s.currentThinking.String(),
					"signature": s.currentSignature.String(),
				})
				s.blocks = append(s.blocks, ReasoningBlock{
					Provider:  "anthropic",
					Type:      "thinking",
					Text:      s.currentThinking.String(),
					Signature: s.currentSignature.String(),
					Raw:       raw,
				})
			}
		case "redacted_thinking":
			if s.currentData != "" {
				raw, _ := json.Marshal(map[string]interface{}{
					"type": "redacted_thinking",
					"data": s.currentData,
				})
				s.blocks = append(s.blocks, ReasoningBlock{
					Provider: "anthropic",
					Type:     "redacted_thinking",
					Raw:      raw,
				})
			}
		case "tool_use":
			args := s.partialInput.String()
			switch {
			case strings.TrimSpace(args) == "":
				args = "{}"
				if s.startInput != nil {
					args = string(s.startInput)
				}
			case s.startInput != nil:
				return s.invalid("tool arguments in both start and delta")
			case !json.Valid([]byte(args)) || !strings.HasPrefix(strings.TrimSpace(args), "{"):
				return s.invalid("tool arguments must be a JSON object")
			}
			toolCall := ToolCall{
				ID:   s.currentBlockID,
				Name: s.currentToolName,
				Args: json.RawMessage(args),
			}
			s.blocks = append(s.blocks, ToolUseBlock{
				ID:    s.currentBlockID,
				Name:  s.currentToolName,
				Input: json.RawMessage(args),
			})
			s.pending = append(s.pending, toolCall)
		}
		if stoppedBlockType == "thinking" || stoppedBlockType == "redacted_thinking" {
			s.streamEvents = append(s.streamEvents, ResponseStreamEvent{
				Type:          ResponseStreamReasoningEnd,
				ReasoningType: stoppedBlockType,
			})
		}
		s.resetCurrentBlock()

	case "message_stop":
		if evt.Type != "message_stop" || s.currentBlockType != "" {
			return s.invalid("invalid message stop or unfinished block")
		}
		s.terminal = true
		if s.IncompleteReason() != "" {
			return "", nil, true, nil
		}
		if (len(s.pending) != 0) != (s.stopReason == "tool_use") {
			return s.invalid("tool calls and stop reason disagree")
		}
		return "", s.pending, true, nil
	}

	return "", nil, false, nil
}

func (s *AnthropicStreamState) resetCurrentBlock() {
	s.currentBlockType = ""
	s.currentBlockID = ""
	s.currentToolName = ""
	s.currentText.Reset()
	s.currentThinking.Reset()
	s.currentSignature.Reset()
	s.currentData = ""
	s.partialInput.Reset()
	s.startInput = nil
}

func (s *AnthropicStreamState) Blocks() []Block {
	blocks := append([]Block(nil), s.blocks...)
	// A disconnect can leave an unfinished text block after a completed
	// tool block. Preserve the text when completion strips the pending call.
	if s.currentBlockType == "text" && s.currentText.Len() != 0 {
		blocks = append(blocks, TextBlock{Text: s.currentText.String()})
	}
	return blocks
}

func (s *AnthropicStreamState) drainResponseStreamEvents() []ResponseStreamEvent {
	if len(s.streamEvents) == 0 {
		return nil
	}
	events := append([]ResponseStreamEvent(nil), s.streamEvents...)
	s.streamEvents = s.streamEvents[:0]
	return events
}

// Usage returns the token counts accumulated from the stream, nil when the
// stream reported none.
func (s *AnthropicStreamState) Usage() *Usage {
	return s.usage
}

// GoogleStreamState tracks current part and tool calls for Google streaming
type GoogleStreamState struct {
	finishReason             string
	failed                   bool
	refusalCategory          string
	nextID                   uint64
	lastTextThoughtSignature string
	usage                    *Usage
}

// ParseLine implements StreamState for Google SSE format
func (s *GoogleStreamState) ParseLine(line string) (string, []ToolCall, bool, error) {
	// Handle data lines
	if strings.HasPrefix(line, "data: ") {
		data := strings.TrimPrefix(line, "data: ")

		parsed, err := ParseGoogleStreamChunk([]byte(data))
		if err != nil {
			s.failed = true
			return "", nil, false, err
		}
		if parsed.FinishReason != "" && (s.finishReason == "" || s.finishReason == "STOP") {
			s.finishReason = parsed.FinishReason
		}

		if parsed.RefusalCategory != "" {
			s.refusalCategory = parsed.RefusalCategory
		}

		// Google restates usageMetadata on each chunk with running totals; the
		// merge keeps the last reported value of every count. The full decode
		// runs only on chunks that carried usage, for the detail counts
		// ParsedStreamUsage does not surface.
		if parsed.Usage.InputTokens != nil || parsed.Usage.OutputTokens != nil || parsed.Usage.TotalTokens != nil {
			s.usage = s.usage.MergedWith(UsageFromPayload([]byte(data)))
		}

		var textContent string
		var newToolCalls []ToolCall

		for _, text := range parsed.TextParts {
			textContent += text
		}
		if parsed.LastTextThoughtSignature != "" {
			s.lastTextThoughtSignature = parsed.LastTextThoughtSignature
		}
		for _, functionCall := range parsed.FunctionCalls {
			args := functionCall.Args
			if len(args) == 0 {
				args = json.RawMessage("{}")
			}
			newToolCalls = append(newToolCalls, ToolCall{
				ID:               s.generateToolCallID(), // Google doesn't provide IDs
				Type:             "function",
				Name:             functionCall.Name,
				Args:             args,
				ThoughtSignature: functionCall.ThoughtSignature,
			})
		}

		return textContent, newToolCalls, false, nil
	}

	return "", nil, false, nil
}

// generateToolCallID creates a unique ID for tool calls (used by Google which doesn't provide IDs)
func (s *GoogleStreamState) generateToolCallID() string {
	s.nextID++
	return fmt.Sprintf("call_%d", s.nextID)
}

// Usage returns the token counts accumulated from the stream, nil when the
// stream reported none.
func (s *GoogleStreamState) Usage() *Usage {
	return s.usage
}
