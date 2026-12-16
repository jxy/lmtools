// Package attempt measures one HTTP exchange as the caller reads its reply.
package attempt

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

type Record struct {
	RequestID      int64          `json:"request_id"`
	Attempt        int64          `json:"attempt"`
	BodySHA256     string         `json:"body_sha256"`
	BodyBytes      int            `json:"body_bytes"`
	Provider       string         `json:"provider"`
	Route          string         `json:"route"`
	Path           string         `json:"upstream_path"`
	Wire           string         `json:"wire"`
	Model          string         `json:"model"`
	ServedModel    string         `json:"served_model,omitempty"`
	Status         int            `json:"status"`
	Stream         bool           `json:"stream"`
	Started        time.Time      `json:"started"`
	Ended          time.Time      `json:"ended"`
	FirstByte      *time.Time     `json:"first_byte"`
	LastByte       *time.Time     `json:"last_byte"`
	DurationNS     int64          `json:"duration_ns"`
	FirstContentNS *int64         `json:"first_content_ns"`
	LastContentNS  *int64         `json:"last_content_ns"`
	MaxGapNS       *int64         `json:"max_content_gap_ns"`
	ContentEvents  int            `json:"content_events"`
	StopReason     string         `json:"stop_reason,omitempty"`
	Terminal       string         `json:"terminal,omitempty"`
	Failure        string         `json:"failure,omitempty"`
	UsageState     string         `json:"usage_state"`
	Usage          map[string]any `json:"usage"`
}

func Wire(path string) string {
	switch {
	case strings.HasSuffix(path, "/messages/count_tokens"):
		return "count_tokens"
	case strings.HasSuffix(path, "/messages"):
		return "messages"
	case strings.HasSuffix(path, "/chat/completions"):
		return "chat"
	case strings.HasSuffix(path, "/responses"), strings.Contains(path, "/responses/"):
		return "responses"
	case strings.Contains(path, "generateContent"), strings.Contains(path, "GenerateContent"):
		return "google"
	case strings.HasSuffix(path, "/embeddings"):
		return "embeddings"
	default:
		return "other"
	}
}

// Observe wraps the response before the retry client can discard it.
func Observe(req *http.Request, rec Record, limit int64, emit func(Record)) func(*http.Response, error) {
	rec.Started = time.Now()
	rec.Wire = Wire(req.URL.Path)
	a := &attemptBody{ctx: req.Context(), record: rec, limit: limit, emit: emit}
	return func(resp *http.Response, err error) {
		if err != nil || resp == nil {
			a.finish("transport_error")
			return
		}
		a.record.Status = resp.StatusCode
		a.record.Stream = strings.HasPrefix(strings.ToLower(resp.Header.Get("Content-Type")), "text/event-stream")
		if resp.Body == nil || resp.Body == http.NoBody {
			a.finish("")
			return
		}
		a.body = resp.Body
		resp.Body = a
	}
}

// Observe exactly what the consumer reads. A retry can drain and close a
// response before a forwarder sees it. Stream parsers can also stop at a
// terminal event without reading EOF.
type attemptBody struct {
	body        io.ReadCloser
	ctx         context.Context
	limit       int64
	emit        func(Record)
	record      Record
	mu          sync.Mutex
	done        bool
	buffer      []byte
	overflow    bool
	finalOutput bool
	event       string
	data        []byte
}

func (a *attemptBody) Read(p []byte) (int, error) {
	n, err := a.body.Read(p)
	now := time.Now()
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.done {
		return n, err
	}
	if n > 0 {
		if a.record.FirstByte == nil {
			a.record.FirstByte = &now
		}
		a.record.LastByte = &now
		if a.record.Stream {
			a.feed(p[:n], now)
		} else {
			a.appendBounded(p[:n])
		}
	}
	if err == io.EOF {
		a.finish("")
	} else if err != nil {
		a.finish("read_error")
	}
	return n, err
}

func (a *attemptBody) Close() error {
	err := a.body.Close()
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.done {
		reason := "closed_early"
		if a.record.Terminal != "" {
			reason = ""
		}
		if err != nil {
			reason = "close_error"
		}
		a.finish(reason)
	}
	return err
}

func (a *attemptBody) finish(failure string) {
	a.done = true
	r := &a.record
	now := time.Now()
	if r.Stream {
		if len(a.buffer) > 0 {
			a.line(a.buffer, now)
		}
		a.dispatch(now)
		if r.Terminal == "" && failure == "" && r.Wire != "google" {
			failure = "interrupted"
		}
	} else if len(a.buffer) > 0 && !a.overflow {
		a.metadata(a.buffer, "", now)
	}
	switch {
	case failure != "" && errors.Is(a.ctx.Err(), context.DeadlineExceeded):
		r.Failure = "timeout"
	case failure != "" && a.ctx.Err() != nil:
		r.Failure = "cancelled"
	case failure != "":
		r.Failure = failure
	case r.Status >= 400:
		r.Failure = "http_error"
	case r.Terminal == "error" || r.Terminal == "response.failed":
		r.Failure = "provider_error"
	case r.Terminal == "response.incomplete":
		r.Failure = "incomplete"
	}
	if a.overflow && (r.Failure == "" || r.Failure == "interrupted" || r.Failure == "closed_early") {
		r.Failure = "observation_limit"
	}
	r.Ended = now
	r.DurationNS = now.Sub(r.Started).Nanoseconds()
	switch {
	case r.Usage == nil:
		r.UsageState = "unknown"
	case r.Failure != "", !a.completeUsage():
		r.UsageState = "partial"
	default:
		r.UsageState = "final"
	}
	a.emit(*r)
	a.buffer = nil
	a.data = nil
}

// A successful HTTP exchange need not contain complete billing data.
// In Messages, output_tokens on message_start is a running count.
func (a *attemptBody) completeUsage() bool {
	r := &a.record
	has := func(key string) bool {
		n, ok := r.Usage[key].(int64)
		return ok && n >= 0
	}
	switch r.Wire {
	case "messages":
		return has("input_tokens") && has("output_tokens") && (!r.Stream || r.StopReason != "" && a.finalOutput)
	case "responses":
		return has("input_tokens") && has("output_tokens")
	case "chat":
		return has("prompt_tokens") && has("completion_tokens")
	case "google":
		return has("promptTokenCount") && has("candidatesTokenCount")
	default:
		return true
	}
}

func (a *attemptBody) appendBounded(p []byte) {
	if a.overflow {
		return
	}
	if int64(len(a.buffer)+len(p)+len(a.data)) > a.limit {
		a.overflow = true
		a.buffer = nil
		a.data = nil
		return
	}
	a.buffer = append(a.buffer, p...)
}

// Read complete SSE records without writing to the wire or retaining the
// transcript. In particular a JSON string or a line may span many reads.
func (a *attemptBody) feed(p []byte, now time.Time) {
	for len(p) > 0 && !a.overflow {
		i := bytes.IndexByte(p, '\n')
		if i < 0 {
			a.appendBounded(p)
			return
		}
		a.appendBounded(p[:i])
		if !a.overflow {
			a.line(bytes.TrimSuffix(a.buffer, []byte{'\r'}), now)
		}
		a.buffer = a.buffer[:0]
		p = p[i+1:]
	}
}

func (a *attemptBody) line(line []byte, now time.Time) {
	if len(line) == 0 {
		a.dispatch(now)
		return
	}
	key, value, _ := bytes.Cut(line, []byte{':'})
	value = bytes.TrimPrefix(value, []byte{' '})
	switch string(key) {
	case "event":
		a.event = string(value)
	case "data":
		if len(a.data) > 0 {
			a.data = append(a.data, '\n')
		}
		a.data = append(a.data, value...)
	}
}

func (a *attemptBody) dispatch(now time.Time) {
	if len(a.data) > 0 && a.event != "ping" {
		if bytes.Equal(bytes.TrimSpace(a.data), []byte("[DONE]")) {
			if a.record.Terminal == "" || a.record.Terminal == "finish_reason" {
				a.record.Terminal = "[DONE]"
			}
		} else {
			a.metadata(a.data, a.event, now)
		}
	}
	a.data = a.data[:0]
	a.event = ""
}

type attemptMetadata struct {
	Model string          `json:"model"`
	Usage json.RawMessage `json:"usage"`
}
type attemptItem struct {
	Type     string `json:"type"`
	Name     string `json:"name"`
	Text     string `json:"text"`
	Thinking string `json:"thinking"`
}

type attemptEvent struct {
	attemptMetadata
	Type          string           `json:"type"`
	StopReason    string           `json:"stop_reason"`
	Message       *attemptMetadata `json:"message"`
	Response      *attemptMetadata `json:"response"`
	UsageMetadata json.RawMessage  `json:"usageMetadata"`
	ContentBlock  *attemptItem     `json:"content_block"`
	Item          *attemptItem     `json:"item"`
	InputTokens   *int64           `json:"input_tokens"`
	Error         json.RawMessage  `json:"error"`
	Choices       []struct {
		Delta struct {
			Content          json.RawMessage   `json:"content"`
			Reasoning        string            `json:"reasoning"`
			ReasoningContent string            `json:"reasoning_content"`
			Tools            []json.RawMessage `json:"tool_calls"`
		} `json:"delta"`
		FinishReason string `json:"finish_reason"`
	} `json:"choices"`
	Candidates []json.RawMessage `json:"candidates"`
	Delta      json.RawMessage   `json:"delta"`
}

func (a *attemptBody) metadata(data []byte, event string, now time.Time) {
	r := &a.record
	var m attemptEvent
	if err := json.Unmarshal(data, &m); err != nil {
		if r.Stream && r.Failure == "" {
			r.Failure = "invalid_event"
		}
		return
	}
	if event == "" {
		event = m.Type
	} else if m.Type != "" && event != m.Type && r.Wire == "messages" {
		r.Failure = "invalid_event"
	}
	hasError := len(m.Error) > 0 && string(m.Error) != "null"
	served := r.Status >= 200 && r.Status < 300 && !hasError && event != "error" && event != "response.failed"
	for _, entry := range []*attemptMetadata{&m.attemptMetadata, m.Message, m.Response} {
		if entry == nil {
			continue
		}
		// The observer sees the original body before HTTP error filtering.
		// Do not turn a rejected request's free text into logged metadata.
		if served && entry.Model != "" {
			r.ServedModel = entry.Model
		}
		r.Usage = mergeUsage(r.Usage, entry.Usage)
	}
	r.Usage = mergeUsage(r.Usage, m.UsageMetadata)
	if r.Wire == "count_tokens" && m.InputTokens != nil {
		r.Usage = map[string]any{"input_tokens": *m.InputTokens}
	}
	// A Messages stream can have usage on message_start and fail
	// before the provider gives its final counts and stop reason.
	if event == "message_delta" {
		var reported struct {
			Output *int64 `json:"output_tokens"`
		}
		if json.Unmarshal(m.Usage, &reported) == nil && reported.Output != nil && *reported.Output >= 0 {
			a.finalOutput = true
		}
		var delta struct {
			Reason string `json:"stop_reason"`
		}
		if json.Unmarshal(m.Delta, &delta) == nil {
			m.StopReason = delta.Reason
		}
	}
	switch m.StopReason {
	case "end_turn", "tool_use", "pause_turn", "stop_sequence", "refusal", "model_context_window_exceeded", "max_tokens":
		r.StopReason = m.StopReason
	}
	if hasError {
		event = "error"
	}
	if !r.Stream {
		if event == "error" && r.Status < 400 {
			r.Failure = "provider_error"
		}
		if r.Wire == "count_tokens" && r.Status == 200 && (m.InputTokens == nil || *m.InputTokens < 0) {
			r.Failure = "invalid_count"
		}
		return
	}
	// A Responses server may send its entire output at completion.
	// Once any delta has arrived, its snapshot is not evidence of a
	// later content event. Never let it hide a long wait at the end.
	if r.Wire == "responses" && r.ContentEvents == 0 && snapshotContent(event, data) {
		a.noteContent(now)
	}
	if event == "error" || event == "response.failed" || event == "response.incomplete" {
		r.Terminal = event
		return
	}
	if event == "message_stop" || event == "response.completed" {
		if r.Terminal == "" {
			r.Terminal = event
		}
		return
	}
	content := false
	switch {
	case event == "content_block_start" && m.ContentBlock != nil:
		// A parameterless tool can have no deltas at all.
		b := m.ContentBlock
		content = b.Text != "" || b.Thinking != "" || (b.Type == "tool_use" && b.Name != "")
	case event == "response.output_item.added" && m.Item != nil:
		content = (m.Item.Type == "function_call" || m.Item.Type == "custom_tool_call") && m.Item.Name != ""
	case event == "content_block_delta":
		var d struct {
			Text, Thinking, Signature string
			Partial                   string `json:"partial_json"`
		}
		if json.Unmarshal(m.Delta, &d) == nil {
			content = d.Text != "" || d.Thinking != "" || d.Signature != "" || d.Partial != ""
		}
	case strings.HasPrefix(event, "response.") && strings.HasSuffix(event, ".delta"):
		content = hasPayload(m.Delta)
	case len(m.Candidates) > 0:
		content = true
	case len(m.Choices) > 0:
		for _, c := range m.Choices {
			d := c.Delta
			content = content || hasPayload(d.Content) || d.Reasoning != "" || d.ReasoningContent != "" || len(d.Tools) > 0
			if c.FinishReason != "" && r.Terminal == "" {
				r.Terminal = "finish_reason"
			}
		}
	}
	if content {
		a.noteContent(now)
	}
}

func (a *attemptBody) noteContent(now time.Time) {
	r := &a.record
	offset := now.Sub(r.Started).Nanoseconds()
	if r.FirstContentNS == nil {
		r.FirstContentNS = &offset
	}
	if r.LastContentNS != nil {
		gap := offset - *r.LastContentNS
		if r.MaxGapNS == nil || gap > *r.MaxGapNS {
			r.MaxGapNS = &gap
		}
	}
	r.LastContentNS = &offset
	r.ContentEvents++
}

func snapshotContent(event string, data []byte) bool {
	switch event {
	case "response.completed", "response.incomplete", "response.output_item.done", "response.output_text.done", "response.refusal.done", "response.reasoning_summary_text.done":
	default:
		return false
	}
	type part struct{ Text, Refusal string }
	type item struct {
		Type, Name       string
		Content, Summary []part
		Encrypted        string `json:"encrypted_content"`
	}
	var snapshot struct {
		part
		Item     item
		Response struct{ Output []item }
	}
	if json.Unmarshal(data, &snapshot) != nil {
		return false
	}
	hasContent := func(i item) bool {
		if (i.Type == "function_call" || i.Type == "custom_tool_call") && i.Name != "" || i.Encrypted != "" {
			return true
		}
		for _, group := range [][]part{i.Content, i.Summary} {
			for _, p := range group {
				if p.Text != "" || p.Refusal != "" {
					return true
				}
			}
		}
		return false
	}
	if snapshot.Text != "" || snapshot.Refusal != "" || hasContent(snapshot.Item) {
		return true
	}
	for _, i := range snapshot.Response.Output {
		if hasContent(i) {
			return true
		}
	}
	return false
}

func hasPayload(data json.RawMessage) bool {
	switch string(data) {
	case "", `""`, "null", "[]", "{}":
		return false
	}
	return true
}

// Copy only known counters. Unknown fields, provider error text and the
// contents of model output must never be copied into the attempt record.
func mergeUsage(dst map[string]any, data json.RawMessage) map[string]any {
	return mergeCounts(dst, data, true)
}

func mergeCounts(dst map[string]any, data json.RawMessage, top bool) map[string]any {
	if len(data) == 0 {
		return dst
	}
	var obj map[string]json.RawMessage
	if json.Unmarshal(data, &obj) != nil {
		return dst
	}
	for key, raw := range obj {
		var value any
		switch key {
		case "input_tokens", "output_tokens", "cache_read_input_tokens", "cache_creation_input_tokens",
			"prompt_tokens", "completion_tokens", "total_tokens", "cached_tokens", "cache_write_tokens", "thinking_tokens", "reasoning_tokens",
			"ephemeral_5m_input_tokens", "ephemeral_1h_input_tokens", "promptTokenCount", "candidatesTokenCount",
			"cachedContentTokenCount", "totalTokenCount", "thoughtsTokenCount", "audio_tokens", "accepted_prediction_tokens", "rejected_prediction_tokens":
			var count *int64
			if json.Unmarshal(raw, &count) != nil || count == nil || *count < 0 {
				continue
			}
			value = *count
		case "input_tokens_details", "output_tokens_details", "cache_creation", "prompt_tokens_details", "completion_tokens_details":
			if !top {
				continue
			}
			inner, _ := dst[key].(map[string]any)
			sub := mergeCounts(inner, raw, false)
			if sub == nil {
				continue
			}
			value = sub
		default:
			continue
		}
		if dst == nil {
			dst = make(map[string]any)
		}
		dst[key] = value
	}
	return dst
}
