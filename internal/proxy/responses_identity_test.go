package proxy

import (
	"context"
	"lmtools/internal/core"
	"lmtools/internal/session"
	"os"
	"path/filepath"
	"testing"
)

func TestReplacedConversationCannotBeReadOrExtended(t *testing.T) {
	ctx := t.Context()
	srv := NewMinimalTestServer(t, &Config{SessionsDir: t.TempDir()})
	s := srv.responsesState
	conv, err := s.createConversation(ctx, nil, "", []core.TypedMessage{core.NewTextMessage("user", "question")})
	if err != nil {
		t.Fatal(err)
	}
	req := &OpenAIResponsesRequest{Input: "continue", Model: "claude-test", Conversation: conv.ID}
	typed, err := OpenAIResponsesRequestToTyped(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	state, _, err := srv.prepareOpenAIResponsesStateForeground(ctx, req, nil, typed)
	if err != nil {
		t.Fatal(err)
	}
	next, err := s.createConversation(ctx, nil, "", []core.TypedMessage{core.NewTextMessage("user", "unrelated")})
	if err != nil {
		t.Fatal(err)
	}
	if conv.Head != next.Head {
		t.Fatal("test requires overlapping message IDs")
	}
	replaceSession(t, s.root, conv.Session, next.Session)
	if _, _, err = srv.conversationItemsForRecord(ctx, conv); err == nil {
		t.Error("listed unrelated conversation items")
	}
	if _, _, err = srv.prepareOpenAIResponsesStateReadOnly(ctx, req, typed); err == nil {
		t.Error("prepared a request using unrelated history")
	}
	resp := &OpenAIResponsesResponse{ID: "resp_replaced", Object: "response", Status: "completed"}
	if err = srv.commitOpenAIResponsesStateWithBlocks(ctx, state, req, typed, resp, req.Model, nil); err == nil {
		t.Error("extended a replacement session after preparation")
	}
	if count := storedMessageCount(t, srv, conv.Session); count != 1 {
		t.Fatalf("replacement has %d messages", count)
	}
}

func replaceSession(t *testing.T, root, number, replacement string) {
	t.Helper()
	oldPath := filepath.Join(root, number)
	if err := os.Rename(oldPath, oldPath+".saved"); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(root, replacement), oldPath); err != nil {
		t.Fatal(err)
	}
}

func TestPreviousResponseCannotReadReplacement(t *testing.T) {
	ctx := context.Background()
	srv := NewMinimalTestServer(t, &Config{SessionsDir: t.TempDir()})
	req := &OpenAIResponsesRequest{Input: "one", Model: "claude-test"}
	typed, err := OpenAIResponsesRequestToTyped(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	state, _, err := srv.prepareOpenAIResponsesStateForeground(ctx, req, nil, typed)
	if err != nil {
		t.Fatal(err)
	}
	resp := &OpenAIResponsesResponse{ID: "resp_original", Object: "response", Status: "completed"}
	if err = srv.commitOpenAIResponsesStateWithBlocks(ctx, state, req, typed, resp, req.Model, nil); err != nil {
		t.Fatal(err)
	}
	s := srv.responsesState
	other, _, err := s.store.Create(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.store.Append(ctx, session.Ref{Session: other.Number}, session.Entry{Role: core.RoleUser, Content: session.Content{Blocks: []core.Block{core.TextBlock{Text: "different"}}}}); err != nil {
		t.Fatal(err)
	}
	replaceSession(t, s.root, state.Session, other.Number)
	req.PreviousResponseID = resp.ID
	if _, _, err = srv.prepareOpenAIResponsesStateReadOnly(ctx, req, typed); err == nil {
		t.Fatal("loaded unrelated messages for previous_response_id")
	}
}

func TestRestoredSessionCannotReuseAnOldMessageRevision(t *testing.T) {
	ctx := t.Context()
	state := newResponsesState(t.TempDir())
	number, root, err := state.createSession(ctx)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(state.root, number)
	snapshot, err := os.ReadFile(filepath.Join(dir, "session.json"))
	if err != nil {
		t.Fatal(err)
	}
	add := func() (string, session.Origin) {
		id, o, err := state.appendMessages(ctx, number, "", root, []core.TypedMessage{core.NewTextMessage("user", "same text")}, "", false)
		if err != nil {
			t.Fatal(err)
		}
		return id, o
	}
	before, old := add()
	if err := os.Rename(dir, dir+".saved"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "session.json"), snapshot, 0o600); err != nil {
		t.Fatal(err)
	}
	after, current := add()
	if before != after || old.Identity != current.Identity || old.Revision == current.Revision {
		t.Fatal(before, after, old, current)
	}
	ref := session.Ref{Session: number, Message: after}
	if _, _, err := state.store.HistoryAt(ref, old); err == nil {
		t.Fatal("old revision still readable")
	}
	if _, err := state.store.AppendAt(ctx, ref, old, session.Entry{Role: core.RoleUser}); err == nil {
		t.Fatal("appended after stale revision")
	}
	if _, o, err := state.store.HistoryAt(ref, session.Origin{}); err != nil || o != current {
		t.Fatal("legacy read", o, err)
	}
}

// Unbound history inspection for legacy store tests only.
// history returns the stored conversation through message base of session
// number, without the conversation items in hidden.
func (s *responsesState) history(number, base string, hidden []storedItem) ([]core.TypedMessage, error) {
	h, err := s.store.History(session.Ref{Session: number, Message: base})
	if err != nil {
		return nil, err
	}
	return withoutItems(h, hidden), nil
}
