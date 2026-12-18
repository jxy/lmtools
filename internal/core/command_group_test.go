//go:build unix

package core

import (
	"context"
	"lmtools/internal/errors"
	"lmtools/internal/processwait"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestTimeoutGroupPreservesOutput(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "survived")
	r := runExecutorStdioCommand(t, UniversalCommandArgs{Command: []string{"/bin/sh", "-c", `echo partial; (sleep 1.35; echo alive > "$1") & wait`, "sh", marker}, Timeout: 1})
	if !strings.Contains(ToolResultBlockFromResult(r, "").Content, "partial") || !strings.Contains(r.CommandStatus, "timeout") {
		t.Fatal(r)
	}
	time.Sleep(480 * time.Millisecond)
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("descendant survived", err)
	}
}

func TestCommandGroupCancellationAndStatus(t *testing.T) {
	r := runExecutorStdioCommand(t, UniversalCommandArgs{Command: []string{"/bin/sh", "-c", "exit 3"}})
	if !strings.Contains(r.CommandStatus, "exit 3") {
		t.Fatal(r)
	}
	r = runExecutorStdioCommand(t, UniversalCommandArgs{Command: []string{"missing-test-executable-lmc"}})
	if !r.NotRun || r.CommandStatus != "" {
		t.Fatal(r)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ready := filepath.Join(t.TempDir(), "ready")
	ch := startExecutorStdioCommandWithContext(t, ctx, UniversalCommandArgs{Command: []string{"sh", "-c", `trap '' TERM; echo ok > "$1"; sleep 12`, "sh", ready}})
	for start := time.Now(); ; {
		if _, err := os.Stat(ready); err == nil {
			break
		}
		if time.Since(start) > time.Second {
			t.Fatal("did not start")
		}
		time.Sleep(time.Millisecond)
	}
	cancel()
	select {
	case r = <-ch:
		if r.Error == "" {
			t.Fatal(r)
		}
	case <-time.After(CommandWaitDelay + time.Second):
		t.Fatal("stuck command group")
	}
}

func TestNormalExitLeavesDetachedChildRunning(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "finished")
	result := runExecutorStdioCommand(t, UniversalCommandArgs{Command: []string{"sh", "-c", `nohup sh -c 'sleep 0.3; echo done > "$1"' sh "$1" </dev/null >/dev/null 2>&1 &`, "sh", marker}})
	if result.Error != "" || !strings.Contains(result.CommandStatus, "exit 0") {
		t.Fatal(result)
	}
	for deadline := time.Now().Add(4 * time.Second); ; {
		if data, err := os.ReadFile(marker); err == nil && string(data) == "done\n" {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("detached worker did not finish after a normal exit")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestDeadlineSurvivesCommandTerminationHandler(t *testing.T) {
	result := runExecutorStdioCommand(t, UniversalCommandArgs{
		Command: []string{"sh", "-c", `trap 'echo cleanup; exit 7' TERM; echo started; sleep 10`},
		Timeout: 1,
	})
	if result.Code != errors.ErrCodeTimeout || !strings.Contains(result.CommandStatus, "timeout") || !strings.Contains(result.Output, "cleanup") {
		t.Fatalf("termination cleanup hid the timeout: %+v", result)
	}
}

func TestBackgroundExitStopsRemainingGroup(t *testing.T) {
	if !processwait.Supported {
		t.Skip("needs a wait without reaping")
	}
	for _, redirect := range []string{"", " >/dev/null 2>&1"} {
		t.Run("redirect="+redirect, func(t *testing.T) {
			e := testJobs(t, RequestOptions{})
			marker := filepath.Join(t.TempDir(), "leaked")
			script := `(trap '' TERM; sleep .4; echo leaked > "$1")` + redirect + ` & echo finished; exit 3`
			if r := jobRun(t, e, jobCommand("sh", "-c", script, "sh", marker)); r.BackgroundJob != 1 {
				t.Fatal(r)
			}
			r := jobRun(t, e, jobAction(1, "wait"))
			if !strings.Contains(r.CommandStatus, "exit 3") || r.Output != "finished\n" {
				t.Fatal(r)
			}
			time.Sleep(600 * time.Millisecond)
			if _, err := os.Stat(marker); !os.IsNotExist(err) {
				t.Fatalf("job left a child running: %v", err)
			}
		})
	}
}

func TestBackgroundCancelReportsCancellationAfterCleanup(t *testing.T) {
	e := testJobs(t, RequestOptions{})
	ready := filepath.Join(t.TempDir(), "ready")
	// Wait for the fork before signalling. Otherwise the shell can start
	// sleep after TERM and defer its trap for the lifetime of that child.
	r := jobRun(t, e, jobCommand("sh", "-c", `trap 'echo cleanup; exit 0' TERM; sleep 5 & echo ok > "$1"; wait`, "sh", ready))
	if r.BackgroundJob != 1 {
		t.Fatal(r)
	}
	for deadline := time.Now().Add(3 * time.Second); ; {
		if _, err := os.Stat(ready); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("missing ready file")
		}
		time.Sleep(10 * time.Millisecond)
	}
	r = jobRun(t, e, jobAction(1, "cancel"))
	if r.Code != errors.ErrCodeCancelled || !strings.Contains(r.CommandStatus, "cancelled") || !strings.Contains(r.Output, "cleanup") {
		t.Fatal(r)
	}
}
