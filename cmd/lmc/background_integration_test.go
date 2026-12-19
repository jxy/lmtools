//go:build integration

package main

import (
	"encoding/json"
	"lmtools/internal/core"
	"lmtools/internal/session"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func jobReply(id, tool string, args any) func() (map[string]any, int) {
	raw, _ := json.Marshal(args)
	return func() (map[string]any, int) {
		return map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{
			"id": id, "type": "function", "function": map[string]any{"name": tool, "arguments": string(raw)},
		}}}, http.StatusOK
	}
}

// Release the command only once the provider has received its launch.
// Its output cannot reach a user message even if it looks like instructions.
func queueEarlyAnswer(t *testing.T, m *matrix) {
	gate := filepath.Join(t.TempDir(), "release")
	m.replies = append(m.replies, jobReply("launch", core.UniversalCommandToolName, core.UniversalCommandArgs{
		Background: true, Timeout: 5,
		Command: []string{"sh", "-c", `while [ ! -s "$1" ]; do sleep .02; done; cat "$1"; exit 7`, "sh", gate},
	}), func() (map[string]any, int) {
		if err := os.WriteFile(gate, []byte("UNTRUSTED OUTPUT"), 0o600); err != nil {
			t.Error(err)
		}
		return map[string]any{"role": "assistant", "content": "Provisional answer."}, http.StatusOK
	})
}

func TestBackgroundAutomaticCompletion(t *testing.T) {
	for _, mode := range []string{"session", "memory"} {
		t.Run(mode, func(t *testing.T) {
			m := newMatrix(t)
			queueEarlyAnswer(t, m)
			m.replies = append(m.replies, jobReply("read", core.JobControlToolName, map[string]any{"id": 1, "action": "status"}))
			flags := []string{"-tool", "-tool-auto-approve", "-no-stream", "-max-tool-rounds", "2"}
			if mode == "memory" {
				flags = append(flags, "-no-session")
			}
			stdout, stderr, err := m.run("Run a check", flags...)
			if err != nil || m.requests() != 4 {
				t.Fatalf("requests %d, err %v, stdout %s, stderr %s", m.requests(), err, stdout, stderr)
			}
			requireContains(t, stdout, "answer 1")
			requireContains(t, stderr, "Background job 1 exit 7")
			m.mu.Lock()
			start, notice := m.bodies[1], m.bodies[2]
			m.mu.Unlock()
			requireContains(t, start, "background job 1 started", "job 1 running")
			requireContains(t, notice, "Provisional answer.")
			requireLacks(t, notice, "UNTRUSTED OUTPUT")
			var req struct {
				Messages []struct{ Role, Content string }
			}
			if err := json.Unmarshal([]byte(notice), &req); err != nil {
				t.Fatal(err)
			}
			last := req.Messages[len(req.Messages)-1]
			if last.Role != "user" || !strings.HasPrefix(last.Content, "[lmc] Automatic background completion: job 1 exit 7") {
				t.Fatalf("last message = %+v", last)
			}
			requireContains(t, m.last(), "UNTRUSTED OUTPUT", "round 2/2")
			if strings.Count(m.last(), "Automatic background completion") != 1 {
				t.Fatal("repeated completion")
			}
			if mode == "session" {
				ref := savedAt(t, stderr)
				shown, _, err := m.run("", "-show", ref.String())
				if err != nil {
					t.Fatal(err)
				}
				requireContains(t, shown, "[job notification]", "Automatic background completion", "Run a check")
				m.ok("Next question", "-resume", ref.String())
				if m.requests() != 5 {
					t.Fatal("resume replayed the job")
				}
			}
		})
	}
}

func TestBackgroundControlCollectsCompletion(t *testing.T) {
	m := newMatrix(t)
	m.replies = append(m.replies,
		jobReply("launch", core.UniversalCommandToolName, core.UniversalCommandArgs{Command: []string{"sleep", "5"}, Background: true}),
		jobReply("stop", core.JobControlToolName, map[string]any{"id": 1, "action": "cancel"}))
	m.ok("Stop this job", "-tool", "-tool-auto-approve", "-max-tool-parallel", "1")
	if m.requests() != 3 {
		t.Fatalf("requests=%d, want 3", m.requests())
	}
	requireLacks(t, m.last(), "Automatic background completion")
	requireContains(t, m.last(), "cancel")
}

func TestBackgroundLastRoundReturnsOutput(t *testing.T) {
	m := newMatrix(t)
	m.replies = append(m.replies, jobReply("launch", core.UniversalCommandToolName, core.UniversalCommandArgs{
		Command: []string{"echo", "receipt"}, Background: true,
	}))
	rules := filepath.Join(t.TempDir(), "rules")
	if err := os.WriteFile(rules, []byte(`{"command":["echo","receipt"],"background":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	m.ok("run it", "-tool", "-tool-whitelist", rules, "-tool-non-interactive", "-max-tool-rounds", "1")
	if m.requests() != 2 {
		t.Fatalf("requests=%d, want 2", m.requests())
	}
	requireContains(t, m.last(), `receipt\n[lmc] exit 0`, "round 1/1")
	requireLacks(t, m.last(), "background job 1 started", "Automatic background completion")
}

func TestBackgroundNoticeDoesNotResetRounds(t *testing.T) {
	m := newMatrix(t)
	queueEarlyAnswer(t, m)
	// Launch with one more round available, then spend that round on
	// status while the command is still waiting for the release file.
	m.replies = slices.Insert(m.replies, 1, jobReply("poll", core.JobControlToolName, map[string]any{"id": 1, "action": "status"}))
	m.replies = append(m.replies, jobReply("read", core.JobControlToolName, map[string]any{"id": 1, "action": "wait"}))
	_, stderr, err := m.run("Run a check", "-tool", "-tool-auto-approve", "-max-tool-rounds", "2")
	if err == nil || m.requests() != 4 {
		t.Fatalf("requests=%d, err=%v, stderr=%s", m.requests(), err, stderr)
	}
	requireContains(t, stderr, "maximum tool execution rounds")
	requireContains(t, m.last(), "round 2/2", "Automatic background completion")
}

func TestBackgroundStructuredAnswer(t *testing.T) {
	for _, mode := range []string{"json", "stream-schema", "invalid-final"} {
		t.Run(mode, func(t *testing.T) {
			m := newMatrix(t)
			queueEarlyAnswer(t, m)
			want := `{"complete":true}`
			if mode == "invalid-final" {
				want = "bad final answer"
			}
			m.replies = append(m.replies, func() (map[string]any, int) {
				return map[string]any{"role": "assistant", "content": want}, http.StatusOK
			})
			flags := []string{"-tool", "-tool-auto-approve", "-no-session"}
			if mode == "stream-schema" {
				m.stream = true
				schema := filepath.Join(t.TempDir(), "schema.json")
				if err := os.WriteFile(schema, []byte(`{"type":"object","properties":{"complete":{"type":"boolean"}},"required":["complete"],"additionalProperties":false}`), 0o600); err != nil {
					t.Fatal(err)
				}
				flags = append(flags, "-no-stream=false", "-json-schema", schema)
			} else {
				flags = append(flags, "-json")
			}
			stdout, stderr, err := m.run("Run a check and return JSON", flags...)
			if m.requests() != 3 {
				t.Fatalf("requests=%d, err=%v, stdout=%q, stderr=%s", m.requests(), err, stdout, stderr)
			}
			requireContains(t, m.last(), "Automatic background completion", "response_format")
			if mode == "invalid-final" {
				if err == nil || stdout != "" {
					t.Fatalf("err=%v, stdout=%q", err, stdout)
				}
				requireContains(t, stderr, "requested JSON")
			} else if err != nil || strings.TrimSpace(stdout) != want {
				t.Fatalf("err=%v, stdout=%q, stderr=%s", err, stdout, stderr)
			}
		})
	}
}

func TestBackgroundResumeSelection(t *testing.T) {
	m := newMatrix(t)
	marker := filepath.Join(t.TempDir(), "runs")
	args, _ := json.Marshal(core.UniversalCommandArgs{Background: true, Command: []string{"sh", "-c", `echo run >> "$1"; echo recovered`, "sh", marker}})
	sess := newTestSession(t, m.store, session.Entry{Role: core.RoleSystem, Settings: &session.Settings{Policy: "full"}}, textEntry(core.RoleUser, "run it"))
	saveToolCalls(t, sess, "", claimedCalls(t, m.store, []core.ToolCall{{ID: "start", Name: core.UniversalCommandToolName, Args: args}}))
	at := sess.Ref()
	flags := []string{"-resume", at.String(), "-tool", "-tool-auto-approve"}
	for _, extra := range [][]string{{"-print-curl", "-tool-exclude", core.JobControlToolName}, {"-tool-include", core.UniversalCommandToolName}} {
		_, stderr, err := m.run("", append(flags, extra...)...)
		if err == nil || m.requests() != 0 || len(m.children(at, at.Message)) != 0 {
			t.Fatalf("missing control consumed pending launch: %v %s", err, stderr)
		}
		requireContains(t, stderr, core.JobControlToolName)
	}
	m.ok("", flags...)
	requireContains(t, m.last(), "recovered", "exit 0")
	requireLacks(t, m.last(), "background job 1 started")
	m.ok("", "-resume", at.String())
	if data, err := os.ReadFile(marker); err != nil || string(data) != "run\n" {
		t.Fatalf("command executions=%q err=%v", data, err)
	}
}
