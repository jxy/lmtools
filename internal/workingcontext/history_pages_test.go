package workingcontext

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"lmtools/internal/contextcfg"
	"lmtools/internal/core"
	"strings"
	"sync"
	"testing"
)

// pageLog is a command output with one line worth finding in its middle.
func pageLog() string {
	var b strings.Builder
	for i := 0; b.Len() < 20000; i++ {
		if i == 700 {
			b.WriteString("CHECKSUM=7f3a91c2e05bd884\n")
		}
		fmt.Fprintf(&b, "[run %05d] INFO ok\n", i)
	}
	return b.String()[:20000]
}

func boundLog(t *testing.T) (*History, string) {
	t.Helper()
	raw := []core.TypedMessage{
		core.NewTextMessage("user", "Find the checksum."),
		{Role: "assistant", Blocks: []core.Block{core.ToolUseBlock{ID: "cat", Name: "universal_command", Input: json.RawMessage(`{"command":["cat","run.log"]}`)}}},
		{Role: "user", Blocks: []core.Block{core.ToolResultBlock{ToolUseID: "cat", Name: "universal_command", Content: pageLog()}}},
	}
	refs := MemoryRefs(raw)
	h := &History{}
	h.Bind(raw, refs, len(raw), MemoryTranscript(refs))
	return h, refs[2].Source + ".0"
}

func decodePage(t *testing.T, v any) map[string]any {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var page map[string]any
	if err := json.Unmarshal(data, &page); err != nil {
		t.Fatal(err)
	}
	return page
}

// A read names where its page starts and how long the whole text is, and
// gives the next offset until the page reaches the end.
func TestHistoryReadReportsOffsetAndLength(t *testing.T) {
	h, ref := boundLog(t)
	ctx := context.Background()
	v, err := h.read(ctx, ref, 4096, 30000)
	if err != nil {
		t.Fatal(err)
	}
	page := decodePage(t, v)
	if page["offset"] != float64(4096) || page["length"] != float64(20000) || page["next_offset"] != float64(8192) || len(page["text"].(string)) != historyPageBytes {
		t.Fatalf("page = offset %v length %v next %v text %d bytes", page["offset"], page["length"], page["next_offset"], len(page["text"].(string)))
	}
	v, err = h.read(ctx, ref, 16384, 0)
	if err != nil {
		t.Fatal(err)
	}
	if page = decodePage(t, v); page["next_offset"] != nil || len(page["text"].(string)) != 20000-16384 {
		t.Fatalf("last page = next %v text %d bytes", page["next_offset"], len(page["text"].(string)))
	}
	if _, err := h.read(ctx, ref, 28672, 0); err == nil || !strings.Contains(err.Error(), "past the end of the 20000 byte text") {
		t.Fatalf("read past the end: %v", err)
	}
}

// One round of history calls returns at most its allowance: a read gets a
// shorter page while 512 bytes are left, is refused after that, and the
// next binding starts a new allowance. Search results count too.
func TestHistoryRoundAllowanceShortensThenRefusesReads(t *testing.T) {
	h, ref := boundLog(t)
	ctx := context.Background()
	h.SetRoundBytes(6000)
	h.Bind(h.messages, h.refs, h.archived, h.transcript)
	v, err := h.read(ctx, ref, 0, 0)
	if err != nil || len(decodePage(t, v)["text"].(string)) != 4096 {
		t.Fatalf("first read: %v", err)
	}
	v, err = h.read(ctx, ref, 4096, 0)
	if err != nil {
		t.Fatal(err)
	}
	if page := decodePage(t, v); len(page["text"].(string)) != 6000-4096 || page["next_offset"] != float64(6000) {
		t.Fatalf("shortened read = %d bytes, next %v", len(page["text"].(string)), page["next_offset"])
	}
	if _, err := h.read(ctx, ref, 6000, 0); err == nil || !strings.Contains(err.Error(), "from offset 6000 in a later round") {
		t.Fatalf("read past the allowance: %v", err)
	}
	h.Bind(h.messages, h.refs, h.archived, h.transcript)
	if _, err := h.CallTool(ctx, "search", json.RawMessage(`{"query":"INFO","scope":"all","limit":12}`)); err != nil {
		t.Fatal(err)
	}
	v, err = h.read(ctx, ref, 6000, 0)
	if err != nil {
		t.Fatal(err)
	}
	if got := len(decodePage(t, v)["text"].(string)); got >= 4096 {
		t.Fatalf("read after a search = %d bytes, want the search's snippets counted", got)
	}

	// Parallel reads share the allowance.
	h.Bind(h.messages, h.refs, h.archived, h.transcript)
	var mu sync.Mutex
	var wg sync.WaitGroup
	returned := 0
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(offset int) {
			defer wg.Done()
			if v, err := h.read(ctx, ref, offset, 0); err == nil {
				mu.Lock()
				returned += len(decodePage(t, v)["text"].(string))
				mu.Unlock()
			}
		}(i * 2048)
	}
	wg.Wait()
	if returned == 0 || returned > 6000 {
		t.Fatalf("a round of parallel reads returned %d bytes, allowance 6000", returned)
	}
}

// A search reserves its snippets: it returns fewer hits when little of the
// round's allowance is left and is refused when nothing is. A read whose
// invalid bytes became longer replacement characters is charged in full.
func TestHistoryRoundAllowanceBoundsSearchesAndGrownReads(t *testing.T) {
	h, ref := boundLog(t)
	ctx := context.Background()
	h.SetRoundBytes(4096 + 2*searchSnippetBytes + 100)
	h.Bind(h.messages, h.refs, h.archived, h.transcript)
	if _, err := h.read(ctx, ref, 0, 0); err != nil {
		t.Fatal(err)
	}
	v, err := h.CallTool(ctx, "search", json.RawMessage(`{"query":"INFO","scope":"all","limit":12}`))
	if err != nil {
		t.Fatal(err)
	}
	if found := v.(hits); len(found.Hits) != 2 || found.Exhausted {
		t.Fatalf("search with room for two snippets returned %d hits, exhausted %t", len(found.Hits), found.Exhausted)
	}
	if _, err := h.CallTool(ctx, "search", json.RawMessage(`{"query":"INFO","scope":"all"}`)); err == nil || !strings.Contains(err.Error(), "search again in a later round") {
		t.Fatalf("search past the allowance: %v", err)
	}

	raw := []core.TypedMessage{{Role: "user", Blocks: []core.Block{core.ToolResultBlock{ToolUseID: "bin", Name: "universal_command", Content: strings.Repeat("\x80", 3000)}}}}
	refs := MemoryRefs(raw)
	h.SetRoundBytes(4000)
	h.Bind(raw, refs, 1, MemoryTranscript(refs))
	v, err = h.read(ctx, refs[0].Source+".0", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if got := len(decodePage(t, v)["text"].(string)); got <= 3000 {
		t.Fatalf("invalid bytes came back as %d bytes; the test needs them to grow", got)
	}
	if _, err := h.read(ctx, refs[0].Source+".0", 0, 0); err == nil {
		t.Fatal("a read after one that returned more than the allowance was not refused")
	}
}

// The live failure: after a large result is paged, the model reads it back
// in one round of four pages. The cut during the tool turn gives those pages
// to the checkpoint writer, and the window pages the history results so the
// request fits.
func TestCutDuringHistoryReadsKeepsWhatWasRead(t *testing.T) {
	ctx := context.Background()
	raw := []core.TypedMessage{
		core.NewTextMessage("user", "Find the checksum."),
		{Role: "assistant", Blocks: []core.Block{core.ToolUseBlock{ID: "cat", Name: "universal_command", Input: json.RawMessage(`{"command":["cat","run.log"]}`)}}},
		{Role: "user", Blocks: []core.Block{core.ToolResultBlock{ToolUseID: "cat", Name: "universal_command", Content: pageLog()}}},
	}
	e := testEngine(contextcfg.Handoff)
	e.CanReadHistory = true
	var sources []string
	e.Write = func(_ context.Context, _, source string) (string, error) {
		sources = append(sources, source)
		return "Read the saved log by offsets.", nil
	}
	refs := MemoryRefs(raw)
	if _, err := e.Project(ctx, raw, refs, MemoryTranscript(refs), false); err != nil || e.current.PagedResult != refs[2].Source {
		t.Fatalf("first cut = %+v: %v", e.current, err)
	}
	ref := refs[2].Source + ".0"

	// A round of four reads saved before the allowance existed.
	e.History.SetRoundBytes(0)
	e.History.Bind(raw, refs, 3, MemoryTranscript(refs))
	calls := core.TypedMessage{Role: "assistant"}
	results := core.TypedMessage{Role: "user"}
	for i := 0; i < 4; i++ {
		offset := i * historyPageBytes
		v, err := e.History.read(ctx, ref, offset, 0)
		if err != nil {
			t.Fatal(err)
		}
		content, _ := json.Marshal(v)
		id := fmt.Sprintf("read%d", i)
		calls.Blocks = append(calls.Blocks, core.ToolUseBlock{ID: id, Name: historyReadTool, Input: json.RawMessage(fmt.Sprintf(`{"ref":%q,"offset":%d}`, ref, offset))})
		results.Blocks = append(results.Blocks, core.ToolResultBlock{ToolUseID: id, Name: historyReadTool, Content: string(content)})
	}
	raw = append(raw, calls, results)
	refs = MemoryRefs(raw)
	sources = nil
	view, err := e.Project(ctx, raw, refs, MemoryTranscript(refs), false)
	if err != nil {
		t.Fatalf("a cut over a round of history reads must fit: %v", err)
	}
	if e.current.Count != len(raw) || !e.current.Continue {
		t.Fatalf("checkpoint = %+v, want a cut through the round", e.current)
	}
	written := strings.Join(sources, "\n")
	// Each page is longer than the room a chunk leaves, so its pieces name
	// ranges inside it.
	for _, want := range []string{
		"[" + ref + " result universal_command via history read bytes 0-",
		"[" + ref + " result universal_command via history read bytes 12288-",
		"-16384 of 20000] ",
		"CHECKSUM=7f3a91c2e05bd884",
	} {
		if !strings.Contains(written, want) {
			t.Fatalf("the writer did not get %q", want)
		}
	}
	batch, _ := json.Marshal(view[len(view)-1])
	if !strings.Contains(string(batch), "History read of "+ref+", bytes 8192-12288 of 20000. The handoff above summarizes it.") {
		t.Fatalf("history results were not paged: %.600s", batch)
	}
	if strings.Contains(string(batch), "CHECKSUM") {
		t.Fatal("a paged history result kept its whole text")
	}
	// A later run without history reads is not told to read again.
	off, _ := json.Marshal(project(raw, e.current, "", false))
	if !strings.Contains(string(off), "History reads are unavailable now, so only these bytes and the handoff are in context.") || strings.Contains(string(off), "Read it again") {
		t.Fatalf("paged history results with history reads off: %.600s", off)
	}

	// A page of a record in the same span adds nothing the writer does not
	// already see, and the tail names pages without their text.
	sources = nil
	if _, err := e.summarize(ctx, "", raw, refs, 0, len(raw)); err != nil {
		t.Fatal(err)
	}
	if written := strings.Join(sources, "\n"); strings.Contains(written, "via history read") {
		t.Fatal("the writer got pages of a record it reads in full")
	}
	tail := shortTail(raw, refs, len(raw), 2000)
	if !strings.Contains(tail, "["+ref+" result universal_command via history read bytes 4096-8192 of 20000]") || strings.Contains(tail, "CHECKSUM") {
		t.Fatalf("tail = %q", tail)
	}
}

// A read saved before results carried their offset takes it from its call.
func TestHistoryPageTakesAnOldReadsOffsetFromItsCall(t *testing.T) {
	calls := core.TypedMessage{Role: "assistant", Blocks: []core.Block{core.ToolUseBlock{ID: "r", Name: historyReadTool, Input: json.RawMessage(`{"ref":"s.0","offset":8192}`)}}}
	old := core.ToolResultBlock{ToolUseID: "r", Name: historyReadTool, Content: `{"ref":"s.0","message":2,"kind":"result","tool":"cat","text":"page text","next_offset":12288}`}
	page, ok := readPage(old, calls)
	if !ok || page.Offset != 8192 || page.Length != 0 || page.Text != "page text" {
		t.Fatalf("page = %+v %v", page, ok)
	}
	if got := pieceHeader(page.label(), page.Offset, page.Offset+len(page.Text), page.Length); got != "\n[s.0 result cat via history read bytes 8192-8201] " {
		t.Fatalf("header = %q", got)
	}
	for _, skipped := range []core.ToolResultBlock{
		{ToolUseID: "r", Name: historyReadTool, Content: "not json", IsError: false},
		{ToolUseID: "r", Name: historyReadTool, Content: old.Content, IsError: true},
		{ToolUseID: "r", Name: "mcp__history__search", Content: old.Content},
	} {
		if _, ok := readPage(skipped, calls); ok {
			t.Fatalf("decoded %+v", skipped)
		}
	}
}

// Checkpoints published before the writer saw history pages keep a handoff
// that leaves them out, so the record format is part of the tag.
func TestCheckpointTagNamesTheRecordFormat(t *testing.T) {
	e := testEngine(contextcfg.Handoff)
	hash := sha256.Sum256([]byte(strings.Join([]string{
		"v3", e.WriterProfile, fmt.Sprint(e.CanReadHistory), fmt.Sprint(e.Binding.PhaseHints()),
		e.Binding.Policy, e.Binding.Notebook, e.Binding.NotebookView(),
		fmt.Sprint(e.Binding.Window), fmt.Sprint(e.Binding.Threshold()), e.writerKey(), archivePrompt,
	}, "\x00")))
	if e.tag() == hex.EncodeToString(hash[:12]) {
		t.Fatal("checkpoints written without history pages share the current tag")
	}
}
