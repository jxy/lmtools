package proxy

import (
	"encoding/json"
	"errors"
	"io"
	"lmtools/internal/core"
	"lmtools/internal/logger"
)

// GoogleStreamParser parses Google AI streaming responses.
type GoogleStreamParser struct {
	handler *AnthropicStreamHandler
}

// NewGoogleStreamParser creates a new Google AI stream parser.
func NewGoogleStreamParser(handler *AnthropicStreamHandler) *GoogleStreamParser {
	return &GoogleStreamParser{handler: handler}
}

// Parse parses a Google AI SSE streaming response.
func (p *GoogleStreamParser) Parse(reader io.Reader) error {
	var seenFinish, hasCalls bool
	if err := consumeSSEStream(reader, func(_ string, raw json.RawMessage) error {
		warnUnknownFields(p.handler.ctx, raw, GoogleResponse{}, "Google stream chunk")

		if logger.From(p.handler.ctx).IsDebugEnabled() {
			var chunk map[string]interface{}
			if err := json.Unmarshal(raw, &chunk); err == nil {
				logger.DebugJSON(logger.From(p.handler.ctx), "Google Stream Chunk", chunk)
			}
		}

		parsed, err := core.ParseGoogleStreamChunk(raw)
		if err != nil {
			return handleStreamError(p.handler.ctx, nil, "GoogleStreamParser", err)
		}
		if seenFinish {
			return nil
		}
		hasCalls = hasCalls || len(parsed.FunctionCalls) > 0
		reason := googleStopReason(parsed.FinishReason, parsed.RefusalCategory, hasCalls)
		seenFinish = reason != ""
		return p.processChunk(parsed, reason)
	}); err != nil {
		return err
	}

	if seenFinish {
		return nil
	}
	// Gemini declares completion with finishReason. A clean EOF without one is
	// still a truncation; synthesizing end_turn would turn a partial generation
	// into a successful message_stop.
	return errors.New("google stream ended before finishReason")
}

func (p *GoogleStreamParser) processChunk(chunk core.ParsedGoogleStreamChunk, stopReason string) error {
	p.handler.setParsedUsage(chunk.Usage)

	for _, text := range chunk.TextParts {
		if text != "" {
			if err := p.handler.SendTextDelta(text); err != nil {
				return err
			}
		}
	}

	for _, functionCall := range chunk.FunctionCalls {
		toolID := functionCall.ID
		if toolID == "" {
			toolID = generateToolUseID()
		}
		blockIndex, err := p.handler.BeginParsedToolUseBlock(nil, toolID, functionCall.Name)
		if err != nil {
			return err
		}

		if len(functionCall.Args) > 0 {
			if err := p.handler.SendToolInputDelta(blockIndex, string(functionCall.Args)); err != nil {
				return err
			}
		}

		if err := p.handler.SendContentBlockStop(blockIndex); err != nil {
			return err
		}
	}

	if stopReason != "" {
		return p.handler.Complete(stopReason)
	}

	return nil
}
