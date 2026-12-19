package core

import (
	"context"
	"encoding/json"
	"fmt"
	"lmtools/internal/errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func testJobs(t *testing.T, cfg RequestOptions) *Executor {
	t.Helper()
	cfg.ToolAutoApprove = true
	if cfg.ToolTimeout == 0 {
		cfg.ToolTimeout = 8 * time.Second
	}
	e, err := NewExecutor(cfg, NewTestLogger(false), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.Close)
	return e
}

func jobCommand(cmd ...string) ToolCall {
	args, _ := json.Marshal(UniversalCommandArgs{Command: cmd, Background: true})
	return ToolCall{ID: "launch", Name: UniversalCommandToolName, Args: args}
}

func jobAction(id int, action string) ToolCall {
	return ToolCall{ID: action, Name: JobControlToolName, Args: json.RawMessage(fmt.Sprintf(`{"id":%d,"action":%q}`, id, action))}
}

func jobRun(t *testing.T, e *Executor, call ToolCall) ToolResult {
	t.Helper()
	return e.ExecuteParallel(t.Context(), []ToolCall{call}, nil)[0]
}

func TestBackgroundCommandLifecycle(t *testing.T) {
	e := testJobs(t, RequestOptions{MaxToolParallel: 2})
	release := filepath.Join(t.TempDir(), "finish")
	start := jobRun(t, e, jobCommand("sh", "-c", `printf ready; while [ ! -f "$1" ]; do sleep 0.03; done; echo done; exit 7`, "sh", release))
	if start.BackgroundJob != 1 || start.Error != "" {
		t.Fatal(start)
	}
	for deadline := time.Now().Add(3 * time.Second); ; {
		status := jobRun(t, e, jobAction(1, "status"))
		if strings.Contains(status.Output, "running") && strings.Contains(status.Output, "ready") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal(status)
		}
		time.Sleep(10 * time.Millisecond)
	}
	cmd, _ := json.Marshal(UniversalCommandArgs{Command: []string{"touch", release}})
	if out := jobRun(t, e, ToolCall{Name: UniversalCommandToolName, ID: "other", Args: cmd}); out.Error != "" {
		t.Fatal(out)
	}
	for _, action := range []string{"wait", "status"} {
		r := jobRun(t, e, jobAction(1, action))
		if r.ID != action || !strings.Contains(r.CommandStatus, "exit 7") || !strings.Contains(r.Output, "readydone") || r.Error == "" {
			t.Fatal(r)
		}
	}
}

func TestBackgroundControlWhenSlotsAreFull(t *testing.T) {
	e := testJobs(t, RequestOptions{MaxToolParallel: 1})
	if r := jobRun(t, e, jobCommand("sleep", "20")); r.BackgroundJob != 1 {
		t.Fatal(r)
	}
	if r := jobRun(t, e, jobCommand("true")); !r.NotRun || !strings.Contains(r.Error, "slots") {
		t.Fatal(r)
	}
	r := e.ExecuteParallel(t.Context(), []ToolCall{
		{ID: "foreground", Name: UniversalCommandToolName, Args: json.RawMessage(`{"command":["echo","next"]}`)},
		jobAction(1, "wait"), jobAction(1, "cancel"),
	}, nil)
	if r[0].Output != "next\n" || r[1].Code != errors.ErrCodeCancelled || r[2].Code != errors.ErrCodeCancelled {
		t.Fatal(r)
	}
}

func TestBackgroundLimits(t *testing.T) {
	e := testJobs(t, RequestOptions{ToolTimeout: 300 * time.Millisecond, ToolMaxOutputBytes: 32})
	if r := jobRun(t, e, jobCommand("/nonexistent/cmd")); r.Error == "" || !r.NotRun || r.BackgroundJob != 0 {
		t.Fatal(r)
	}
	for _, c := range []ToolCall{jobAction(1, "wait"), jobAction(0, "status"), jobAction(1, "invalid")} {
		if r := jobRun(t, e, c); !r.NotRun || r.Error == "" {
			t.Fatal(r)
		}
	}
	if r := jobRun(t, e, jobCommand("sh", "-c", "printf 'abcdefghijklmnopqrstuvwxyz0123456789-END'; exec sleep 5")); r.BackgroundJob != 1 {
		t.Fatal(r)
	}
	r := jobRun(t, e, jobAction(1, "wait"))
	if r.Code != errors.ErrCodeTimeout || !r.Truncated || !strings.HasSuffix(r.Output, "-END") || len(r.Output) > 32 {
		t.Fatal(r)
	}
}

func TestBackgroundRedirectionClaims(t *testing.T) {
	e := testJobs(t, RequestOptions{})
	path := filepath.Join(t.TempDir(), "out")
	arg := UniversalCommandArgs{Command: []string{"sleep", "10"}, StdoutFile: path, Background: true}
	run := func() ToolResult {
		data, _ := json.Marshal(arg)
		return jobRun(t, e, ToolCall{ID: "c", Name: UniversalCommandToolName, Args: data})
	}
	if r := run(); r.BackgroundJob != 1 {
		t.Fatal(r)
	}
	alias := path + ".link"
	if err := os.Link(path, alias); err != nil {
		t.Fatal(err)
	}
	arg = UniversalCommandArgs{Command: []string{"true"}, StdinFile: alias}
	if r := run(); !r.NotRun || !strings.Contains(r.Error, "running background job") {
		t.Fatal(r)
	}
	arg.StdinFile = ""
	arg.StdoutFile = path
	if r := run(); !r.NotRun {
		t.Fatal(r)
	}
	jobRun(t, e, jobAction(1, "cancel"))
	if r := run(); r.Error != "" {
		t.Fatal(r)
	}
}

func TestBackgroundApprovalChannels(t *testing.T) {
	cmd := UniversalCommandArgs{Command: []string{"run"}, Background: true}
	for _, rule := range []string{`["run"]`, `{"command":["run"],"stdin":false}`} {
		grant, err := parseCommandRule(rule, matchBareCommandOnly)
		if err != nil || grant.matches(cmd) {
			t.Fatalf("granted %s: %v", rule, err)
		}
		deny, err := parseCommandRule(rule, matchAnyCall)
		if err != nil || !deny.matches(cmd) {
			t.Fatalf("missed denial %s: %v", rule, err)
		}
	}
	suggestion := suggestedCommandRuleJSON(&cmd)
	grant, err := parseCommandRule(suggestion, matchBareCommandOnly)
	if err != nil || !grant.matches(cmd) {
		t.Fatal(suggestion, err)
	}
	cmd.Background = false
	if grant.matches(cmd) {
		t.Error("background rule granted foreground call")
	}
	e := testJobs(t, RequestOptions{ExcludedTools: []string{JobControlToolName}})
	if r := jobRun(t, e, jobCommand("true")); !r.NotRun {
		t.Fatal(r)
	}
}

func TestBackgroundTurnCleanup(t *testing.T) {
	e := testJobs(t, RequestOptions{})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	r := e.ExecuteParallel(ctx, []ToolCall{jobCommand("sleep", "10")}, nil)
	if r[0].BackgroundJob != 1 {
		t.Fatal(r)
	}
	cancel()
	e.Close()
	if j := e.background.list[0]; !j.finished() || j.result.Code != errors.ErrCodeCancelled {
		t.Fatal(j.result)
	}
}

func TestBackgroundFeedback(t *testing.T) {
	e := testJobs(t, RequestOptions{})
	jobRun(t, e, jobCommand("true"))
	jobRun(t, e, jobCommand("sleep", "10"))
	<-e.background.list[0].done
	first := e.background.feedback(nil)
	if !strings.Contains(first, "job 1 exit 0") || !strings.Contains(first, "job 2 running") {
		t.Fatal(first)
	}
	if next := e.background.feedback(nil); next != "job 2 running" {
		t.Fatal(next)
	}
	jobRun(t, e, jobAction(2, "cancel"))
	if e.background.pending() || e.background.feedback(nil) != "" {
		t.Fatal("repeated completion")
	}
}

func TestBackgroundWaitBatchesNotices(t *testing.T) {
	e := testJobs(t, RequestOptions{})
	store := NewMemorySessionStore("", "")
	tc := ToolContext{Ctx: t.Context(), ExecCfg: ToolExecutionConfig{Store: store}}
	jobRun(t, e, jobCommand("true"))
	jobRun(t, e, jobCommand("false"))
	if err := e.background.notify(tc); err != nil {
		t.Fatal(err)
	}
	msgs, _ := store.Messages("")
	if len(msgs) != 1 || !IsJobNotice(msgs[0].Blocks) || e.background.pending() {
		t.Fatal(msgs)
	}
	text := msgs[0].Blocks[0].(TextBlock).Text
	if !strings.Contains(text, "job 1 exit 0") || !strings.Contains(text, "job 2 exit 1") {
		t.Fatal(text)
	}
	jobRun(t, e, jobCommand("sleep", "10"))
	var cancel context.CancelFunc
	tc.Ctx, cancel = context.WithCancel(t.Context())
	cancel()
	if err := e.background.notify(tc); err != context.Canceled {
		t.Fatalf("cancelled notice: %v", err)
	}
	if msgs, _ := store.Messages(""); len(msgs) != 1 {
		t.Fatal(msgs)
	}
}

func TestBackgroundFullPoolDoesNotBlockNextRound(t *testing.T) {
	for _, sameBatch := range []bool{false, true} {
		t.Run(fmt.Sprintf("same-batch=%v", sameBatch), func(t *testing.T) {
			e := testJobs(t, RequestOptions{MaxToolParallel: 1})
			launch := jobCommand("sleep", "5")
			if !sameBatch {
				if r := jobRun(t, e, launch); r.BackgroundJob != 1 {
					t.Fatal(r)
				}
			}
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			calls := []ToolCall{launch, commandCall("queued", "echo", "hello")}
			if !sameBatch {
				calls[0] = jobAction(1, "status")
			}
			claim := &recordingClaim{}
			e.SetRecorder(claim)
			r := e.ExecuteParallel(ctx, calls, nil)
			record := strings.Join(claim.events, " ")
			if strings.Contains(record, "started queued") || !strings.Contains(record, "finished queued notrun=true") {
				t.Fatal(record)
			}
			if ctx.Err() != nil || !r[1].NotRun || !strings.Contains(r[1].Error, "slots") {
				t.Fatalf("expected prompt rejection while full, got %+v", r)
			}
			if !sameBatch && !strings.Contains(r[0].Output, "running") {
				t.Fatal(r[0])
			}
			jobRun(t, e, jobAction(1, "cancel"))
			if r := jobRun(t, e, calls[1]); r.Output != "hello\n" {
				t.Fatal(r)
			}
		})
	}
}

func TestBackgroundWaitLetsOtherSlotsMakeProgress(t *testing.T) {
	e := testJobs(t, RequestOptions{MaxToolParallel: 2, ToolTimeout: 3 * time.Second})
	gate := filepath.Join(t.TempDir(), "release")
	if r := jobRun(t, e, jobCommand("sh", "-c", `while [ ! -f "$1" ]; do sleep .02; done; echo released`, "sh", gate)); r.BackgroundJob != 1 {
		t.Fatal(r)
	}
	if r := jobRun(t, e, jobCommand("sleep", "8")); r.BackgroundJob != 2 {
		t.Fatal(r)
	}
	// Cancelling job 2 frees the slot needed to unblock job 1.
	r := e.ExecuteParallel(t.Context(), []ToolCall{
		jobAction(1, "wait"), commandCall("release", "touch", gate), jobAction(2, "cancel"),
	}, nil)
	if r[0].Output != "released\n" || r[0].Error != "" || r[1].Error != "" || r[2].Code != errors.ErrCodeCancelled {
		t.Fatal(r)
	}
}

func TestBackgroundRedirectSurvivesRename(t *testing.T) {
	for _, stream := range []string{"input", "output"} {
		t.Run(stream, func(t *testing.T) {
			e := testJobs(t, RequestOptions{})
			path := filepath.Join(t.TempDir(), "log")
			args := UniversalCommandArgs{Command: []string{"sleep", "8"}, Background: true}
			if stream == "input" {
				if err := os.WriteFile(path, []byte("original"), 0o600); err != nil {
					t.Fatal(err)
				}
				args.StdinFile = path
			} else {
				args.StdoutFile = path
			}
			r := jobRun(t, e, ToolCall{Name: UniversalCommandToolName, ID: "launch", Args: marshalCommandArgs(t, args)})
			if r.BackgroundJob != 1 {
				t.Fatal(r)
			}
			moved := path + ".old"
			if err := os.Rename(path, moved); err != nil {
				t.Fatal(err)
			}
			// A replacement under the original name cannot identify the file the job holds.
			if err := os.WriteFile(path, []byte("replacement"), 0o600); err != nil {
				t.Fatal(err)
			}
			if stream == "input" {
				reader := UniversalCommandArgs{Command: []string{"cat"}, StdinFile: moved}
				if r := jobRun(t, e, ToolCall{Name: UniversalCommandToolName, ID: "read", Args: marshalCommandArgs(t, reader)}); r.Output != "original" {
					t.Fatal(r)
				}
			}
			args = UniversalCommandArgs{Command: []string{"echo", "overwrite"}, StdoutFile: moved}
			call := ToolCall{Name: UniversalCommandToolName, ID: "overwrite", Args: marshalCommandArgs(t, args)}
			if r := jobRun(t, e, call); !r.NotRun || !strings.Contains(r.Error, "running background job") {
				t.Fatal(r)
			}
			if stream == "input" {
				assertFileContents(t, moved, "original")
			}
			jobRun(t, e, jobAction(1, "cancel"))
			if r := jobRun(t, e, call); r.Error != "" {
				t.Fatal(r)
			}
		})
	}
}
