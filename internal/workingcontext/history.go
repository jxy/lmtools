// Package workingcontext constructs the model's view of a saved conversation.
package workingcontext

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"lmtools/internal/contextstate"
	"lmtools/internal/core"
	"lmtools/internal/mcp"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

//go:embed history.txt
var historyInstructions string

//go:embed phase_hint.txt
var phaseHintInstructions string

type Record struct {
	Ref     string `json:"ref"`
	Turn    int    `json:"message"`
	Kind    string `json:"kind"`
	At      string `json:"at,omitempty"`
	Tool    string `json:"tool,omitempty"`
	IsError bool   `json:"is_error,omitempty"`
	Capture string `json:"capture_note,omitempty"`
	Text    string `json:"-"`
}

// historyReadTool is the qualified name a saved history read carries.
var historyReadTool = mcp.QualifiedName("history", "read")

// historyPage is the text a successful history read returned, placed in
// the record it came from. Length is zero for a read saved before results
// carried it.
type historyPage struct {
	Ref, Kind, Tool string
	Offset, Length  int
	Text            string
}

// label names the page's record and how the text was obtained.
func (p historyPage) label() string {
	return fmt.Sprintf("%s %s %s via history read", p.Ref, p.Kind, p.Tool)
}

// source is the saved message the page's record belongs to.
func (p historyPage) source() string {
	source, _, _ := strings.Cut(p.Ref, ".")
	return source
}

// readPage decodes a saved history read result. A result saved before
// results carried their offset takes it from its call among calls.
func readPage(result core.ToolResultBlock, calls core.TypedMessage) (historyPage, bool) {
	if result.IsError || result.Name != historyReadTool {
		return historyPage{}, false
	}
	var page struct {
		Ref, Kind, Tool, Text string
		Offset                *int
		Length                int
	}
	if json.Unmarshal([]byte(result.Content), &page) != nil || page.Ref == "" || page.Text == "" {
		return historyPage{}, false
	}
	offset := 0
	if page.Offset != nil {
		offset = *page.Offset
	} else {
		for _, block := range calls.Blocks {
			if call, ok := block.(core.ToolUseBlock); ok && call.ID == result.ToolUseID {
				var args struct{ Offset int }
				_ = json.Unmarshal(call.Input, &args)
				offset = args.Offset
			}
		}
	}
	return historyPage{Ref: page.Ref, Kind: page.Kind, Tool: page.Tool, Offset: offset, Length: page.Length, Text: page.Text}, true
}

// historyPages returns the pages of the successful history reads among
// msg's results, whose calls are in calls.
func historyPages(msg, calls core.TypedMessage) []historyPage {
	var pages []historyPage
	for _, block := range msg.Blocks {
		if result, ok := block.(core.ToolResultBlock); ok {
			if page, ok := readPage(result, calls); ok {
				pages = append(pages, page)
			}
		}
	}
	return pages
}

// IsHistoryTool recognizes the local service's qualified tool names in saved records.
func IsHistoryTool(name string) bool {
	tool, ok := strings.CutPrefix(name, mcp.QualifiedPrefix+"history__")
	return ok && slices.ContainsFunc(historyDefs, func(t mcp.Tool) bool { return t.Name == tool })
}

func Records(msg core.TypedMessage, ref string, index int) []Record {
	if msg.Role != "user" && msg.Role != "assistant" && msg.Role != "tool" {
		return nil
	}
	var records []Record
	var capture string
	for _, v := range msg.Blocks {
		if b, ok := v.(core.TextBlock); ok && strings.HasPrefix(b.Text, "Note: Output for tool '") {
			capture = b.Text[:mcp.TextBoundary(b.Text, min(len(b.Text), 512))]
		}
	}
	for i, v := range msg.Blocks {
		r := Record{Ref: fmt.Sprintf("%s.%d", ref, i), Turn: index + 1, Kind: msg.Role}
		switch b := v.(type) {
		case core.TextBlock:
			if b.Host != "" {
				continue
			}
			r.Text = b.Text
		case core.ToolUseBlock:
			if IsHistoryTool(b.Name) {
				continue
			}
			r.Kind = "call"
			r.Tool = b.Name
			r.Text = string(b.Input)
			if b.InputString != "" {
				r.Text = b.InputString
			}
		case core.ToolResultBlock:
			if IsHistoryTool(b.Name) {
				continue
			}
			r.Kind = "result"
			r.Tool = b.Name
			r.Text = b.Content
			r.IsError = b.IsError
			r.Capture = capture
			if len(b.Images) > 0 {
				r.Capture = strings.TrimSpace(fmt.Sprintf("%s\nAttached images: %d. History reads return the captured text.", capture, len(b.Images)))
			}
		case core.ImageBlock:
			r.Text = fmt.Sprintf("[attached image %q]", b.Name)
		default:
			continue
		}
		records = append(records, r)
	}
	return records
}

type History struct {
	mu sync.RWMutex
	historyView
	phaseHints  bool
	unavailable bool
	roundBytes  int
}

// Each call keeps the branch snapshot it started with while Bind installs the next.
type historyView struct {
	minimum  int
	messages []core.TypedMessage
	refs     []contextstate.Ref
	archived int
	// transcript is where the bound history is kept; the tools answer only
	// while the message it continues exists.
	transcript Transcript
	// allowance is what the round of calls this binding serves may still
	// read. The calls copy the view and share it.
	allowance *roundAllowance
}

// historyPageBytes is the most one history read returns, and
// minHistoryPage the least a read cut short by the round's allowance
// returns before it is refused instead.
const (
	historyPageBytes = 4096
	minHistoryPage   = 512
)

// A search returns defaultSearchHits snippets unless asked for others, at
// most maxSearchHits, each of at most searchSnippetBytes.
const (
	defaultSearchHits  = 5
	maxSearchHits      = 12
	searchSnippetBytes = 280
)

// roundAllowance bounds the bytes one round of history calls returns, so
// a round of parallel reads cannot fill a small window that a cut during the
// tool turn then cannot free. Zero bytes means no bound.
type roundAllowance struct {
	mu    sync.Mutex
	bytes int
	used  int
}

// take reserves up to want bytes and returns how many it reserved.
func (a *roundAllowance) take(want int) int {
	if a == nil || a.bytes == 0 {
		return want
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	n := max(0, min(want, a.bytes-a.used))
	a.used += n
	return n
}

// give returns reserved bytes a call did not use.
func (a *roundAllowance) give(n int) {
	if a == nil || a.bytes == 0 || n <= 0 {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.used = max(0, a.used-n)
}

// settle accounts for a call that reserved granted bytes and returned
// used: it gives back what it did not use, or charges what it returned
// beyond the reservation, as when invalid UTF-8 became replacement
// characters.
func (a *roundAllowance) settle(granted, used int) {
	if used > granted {
		a.charge(used - granted)
	} else {
		a.give(granted - used)
	}
}

// charge counts bytes a call has already returned, past the bound if need
// be, so later reads in the round get less.
func (a *roundAllowance) charge(n int) {
	if a == nil || a.bytes == 0 {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.used += n
}

// Keep the advertised interface stable if a REPL switches to a model
// whose capacity is unknown. Its receipt must accurately describe the action.
func (h *History) SetCompactionAvailable(available bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.unavailable = !available
}

// Bind installs the history the tools read, kept in transcript t, for the
// next round of calls. Each binding starts a new round allowance.
func (h *History) Bind(messages []core.TypedMessage, refs []contextstate.Ref, archived int, t Transcript) {
	h.bindRound(messages, refs, archived, t, 0)
}

func (h *History) bindRound(messages []core.TypedMessage, refs []contextstate.Ref, archived int, t Transcript, minimum int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.minimum = minimum
	h.messages = messages
	h.refs = refs
	h.archived = archived
	h.transcript = t
	h.allowance = &roundAllowance{bytes: h.roundBytes}
}

// SetRoundBytes bounds the bytes one round of history calls returns from
// the next binding on; zero removes the bound.
func (h *History) SetRoundBytes(n int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.roundBytes = max(0, n)
}

type phaseDecision struct {
	Accepted bool `json:"handoff_after_batch"`
	Progress int  `json:"estimated_new_tokens"`
	Minimum  int  `json:"minimum_tokens"`
}

// Decide from the immutable history before the parallel batch began. A
// pending call being resumed can already have its assistant message stored.
func (v historyView) decidePhase() phaseDecision {
	end := len(v.messages)
	if end > v.archived && v.messages[end-1].Role == "assistant" && hasCall(v.messages[end-1]) {
		end--
	}
	start := v.archived
	if start == 0 && start < end && v.messages[start].Role == "system" {
		start++
	}
	progress := estimate(v.messages[start:end], 0)
	return phaseDecision{Accepted: v.minimum > 0 && progress >= v.minimum, Progress: progress, Minimum: v.minimum}
}

// Only an accepted receipt from the most recent completed batch counts.
// Never reconstruct eligibility from later work or a model's text.
func phaseRequest(messages []core.TypedMessage) bool {
	i := len(messages) - 1
	if i < 1 || !completedBatch(messages, i) {
		return false
	}
	for _, b := range messages[i].Blocks {
		r, ok := b.(core.ToolResultBlock)
		if !ok || r.IsError || !r.Handoff {
			continue
		}
		for _, block := range messages[i-1].Blocks {
			if c, ok := block.(core.ToolUseBlock); ok && c.ID == r.ToolUseID && c.Name == "mcp__history__request_compaction" {
				return true
			}
		}
	}
	return false
}

var (
	historyKinds  = []string{"", "user", "assistant", "call", "result", "tool"}
	historyScopes = []string{"", "default", "all", "archived"}
)

var historyDefs = func() []mcp.Tool {
	kind := map[string]any{"type": "string", "enum": historyKinds}
	scope := map[string]any{"type": "string", "enum": historyScopes}
	s := map[string]string{"type": "string"}
	n := map[string]string{"type": "integer"}
	return []mcp.Tool{
		mcp.ObjectTool("search", "Find a literal string on this branch across all prior windows. By default skip the current user question and history-tool traffic. Use scope all to include the current question, archived for the compacted prefix. Filter by tool name or kind (call for arguments, result for output). An exhausted exact match search is definitive for the reported scope.", map[string]any{"query": s, "kind": kind, "tool": s, "scope": scope, "offset": n, "limit": n}, "query"),
		mcp.ObjectTool("read", "Read original text at a source ref and byte offset, at most 4096 bytes per call. Use the offset from search. A result gives the text's length in bytes and, unless it reaches the end, the next offset.", map[string]any{"ref": s, "offset": n, "limit": n}, "ref"),
		mcp.ObjectTool("request_compaction", "Request a handoff after this tool batch. The result gives the decision, estimated progress and minimum in tokens.", map[string]any{}),
	}
}()

func (h *History) Definitions() []mcp.Tool {
	if h.phaseHints {
		return historyDefs
	}
	return historyDefs[:2]
}

type hit struct {
	Record
	Offset  int    `json:"offset"`
	Snippet string `json:"snippet"`
}
type hits struct {
	Status    string `json:"status"`
	Hits      []hit  `json:"hits"`
	Messages  int    `json:"covered_messages"`
	Archived  int    `json:"archived_messages"`
	Exhausted bool   `json:"exhausted"`
	Next      int    `json:"next_offset,omitempty"`
}
type query struct {
	Query, Kind, Tool, Scope string
	Offset, Limit            int
}

// A literal has at most four bytes per rune after Unicode case folding.
// Overlap adjacent chunks by that bound so a match can cross a cancellation check.
func findHistoryMatch(ctx context.Context, re *regexp.Regexp, text string, overlap int) ([]int, error) {
	const step = 64 << 10
	for start := 0; ; {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		end := mcp.TextBoundary(text, start+min(len(text)-start, step))
		until := mcp.TextBoundary(text, end+min(len(text)-end, overlap))
		if at := re.FindStringIndex(text[start:until]); at != nil {
			at[0] += start
			at[1] += start
			return at, nil
		}
		if until == len(text) {
			return nil, nil
		}
		start = end
	}
}

func (h *historyView) search(ctx context.Context, p query) (hits, error) {
	result := hits{Hits: []hit{}, Messages: len(h.refs), Archived: h.archived, Exhausted: true, Status: "no matching original record in this scope"}
	if strings.TrimSpace(p.Query) == "" || len(p.Query) > 512 || p.Offset < 0 || p.Limit < 0 {
		return result, fmt.Errorf("supply a literal query of 1–512 bytes and nonnegative pagination")
	}
	if !slices.Contains(historyKinds, p.Kind) {
		return result, fmt.Errorf("unknown kind %q, use %s or omit kind", p.Kind, strings.Join(historyKinds[1:], ", "))
	}
	if !slices.Contains(historyScopes, p.Scope) {
		return result, fmt.Errorf("unknown scope %q, use %s or omit scope", p.Scope, strings.Join(historyScopes[1:], ", "))
	}
	if p.Scope == "archived" {
		result.Messages = h.archived
	}
	skipUser := -1
	if p.Scope == "" || p.Scope == "default" {
		for i := len(h.refs) - 1; i >= 0; i-- {
			m := h.messages[i]
			if m.Role == "assistant" && !hasCall(m) {
				break
			}
			if m.Role == "user" && !resultMessage(m) {
				skipUser = i
				break
			}
		}
	}
	visibleBlocks := 0
	if p.Limit == 0 {
		p.Limit = defaultSearchHits
	}
	p.Limit = min(p.Limit, maxSearchHits)
	re, err := regexp.Compile("(?i)" + regexp.QuoteMeta(p.Query))
	if err != nil {
		return result, err
	}
	overlap := utf8.RuneCountInString(p.Query) * utf8.UTFMax
	seen := 0
	for i, ref := range h.refs[:result.Messages] {
		if i == skipUser {
			continue
		}
		if err := ctx.Err(); err != nil {
			return result, err
		}
		for _, r := range Records(h.messages[i], ref.Source, i) {
			if !ref.At.IsZero() {
				r.At = ref.At.UTC().Format(time.RFC3339Nano)
			}
			visibleBlocks++
			// The tool role can carry plain text. Structured outputs
			// are result blocks even when the enclosing role is user.
			toolOutput := p.Kind == "tool" && r.Kind == "result"
			if p.Kind != "" && r.Kind != p.Kind && !toolOutput {
				continue
			}
			if p.Tool != "" && !strings.EqualFold(r.Tool, p.Tool) && !strings.HasSuffix(r.Tool, "__"+p.Tool) {
				continue
			}
			at := 0
			for at <= len(r.Text) {
				pos, err := findHistoryMatch(ctx, re, r.Text[at:], overlap)
				if err != nil {
					return result, err
				}
				if pos == nil {
					if at != 0 || !re.MatchString(r.Tool) {
						break
					}
					pos = []int{0, len(r.Text) + 1} // one hit on the tool label
				}
				begin := at + pos[0]
				if seen >= p.Offset {
					if len(result.Hits) >= p.Limit {
						result.Next = seen
						result.Exhausted = false
						return result, nil
					}
					start := mcp.TextBoundary(r.Text, max(0, begin-64))
					text, _, err := mcp.SliceText(r.Text, start, searchSnippetBytes, searchSnippetBytes)
					if err != nil {
						return result, err
					}
					result.Hits = append(result.Hits, hit{r, start, text})
					result.Status = "matched"
				}
				seen++
				at += pos[1]
			}
		}
	}
	if visibleBlocks == 0 {
		result.Status = "empty history scope; no earlier evidence is available"
	}
	return result, nil
}

func (h *historyView) read(ctx context.Context, ref string, offset, limit int) (any, error) {
	source, block, ok := strings.Cut(ref, ".")
	b, err := strconv.Atoi(block)
	if !ok || err != nil || b < 0 {
		return nil, fmt.Errorf("invalid source ref")
	}
	for i, r := range h.refs {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if r.Source != source {
			continue
		}
		for _, rec := range Records(h.messages[i], source, i) {
			if !r.At.IsZero() {
				rec.At = r.At.UTC().Format(time.RFC3339Nano)
			}
			if rec.Ref != ref {
				continue
			}
			want := historyPageBytes
			if limit > 0 {
				want = min(want, limit)
			}
			if offset >= 0 && offset <= len(rec.Text) {
				want = min(want, len(rec.Text)-offset)
			}
			granted := h.allowance.take(want)
			if granted < want && granted < minHistoryPage {
				h.allowance.give(granted)
				return nil, fmt.Errorf("history calls in this round already returned as much as one round can in this context window; read %s from offset %d in a later round", ref, offset)
			}
			text, next, err := mcp.SliceText(rec.Text, offset, limit, max(granted, 1))
			if err != nil {
				h.allowance.give(granted)
				return nil, err
			}
			h.allowance.settle(granted, len(text))
			return struct {
				Record
				Offset int    `json:"offset"`
				Length int    `json:"length"`
				Text   string `json:"text"`
				Next   int    `json:"next_offset,omitempty"`
			}{rec, offset, len(rec.Text), text, next}, nil
		}
	}
	return nil, fmt.Errorf("source ref is outside the available branch or no longer exists")
}

func (h *History) CallTool(ctx context.Context, name string, args json.RawMessage) (any, error) {
	h.mu.RLock()
	view, hints, unavailable := h.historyView, h.phaseHints, h.unavailable
	h.mu.RUnlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if name == "request_compaction" && hints {
		if err := mcp.Arguments(args, &struct{}{}); err != nil {
			return nil, err
		}
		if unavailable {
			return nil, fmt.Errorf("compaction is unavailable with the current model and window settings")
		}
		if view.transcript != nil {
			if err := view.transcript.Current(ctx); err != nil {
				return nil, err
			}
		}
		return view.decidePhase(), nil
	}
	if view.transcript != nil {
		if err := view.transcript.Current(ctx); err != nil {
			return nil, err
		}
	}
	switch name {
	case "search":
		var p query
		if err := mcp.Arguments(args, &p); err != nil {
			return nil, err
		}
		// Reserve the snippets before searching, so a round of searches
		// stays within the allowance as reads do: fewer hits per page
		// when little is left, none once nothing is.
		granted := 0
		if p.Limit >= 0 {
			hits := p.Limit
			if hits == 0 {
				hits = defaultSearchHits
			}
			hits = min(hits, maxSearchHits)
			granted = view.allowance.take(hits * searchSnippetBytes)
			if granted < searchSnippetBytes {
				view.allowance.give(granted)
				return nil, fmt.Errorf("history calls in this round already returned as much as one round can in this context window; search again in a later round")
			}
			p.Limit = min(hits, granted/searchSnippetBytes)
		}
		result, err := view.search(ctx, p)
		returned := 0
		if err == nil {
			for _, hit := range result.Hits {
				returned += len(hit.Snippet)
			}
		}
		view.allowance.settle(granted, returned)
		return result, err
	case "read":
		var p struct {
			Ref           string
			Offset, Limit int
		}
		if err := mcp.Arguments(args, &p); err != nil {
			return nil, err
		}
		return view.read(ctx, p.Ref, p.Offset, p.Limit)
	default:
		return nil, fmt.Errorf("unknown history tool %q", name)
	}
}
