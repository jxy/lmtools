//go:build integration && (darwin || freebsd || linux)

package main

import (
	"context"
	"lmtools/internal/core"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// The mock ends its answer only after the shell installed its TERM trap.
// The stopped file distinguishes graceful cleanup from an abrupt CLI exit.
func backgroundWaitCommand(t *testing.T, flags ...string) (*matrix, *exec.Cmd, string) {
	t.Helper()
	m := newMatrix(t)
	dir := t.TempDir()
	m.replies = append(m.replies, jobReply("start", core.UniversalCommandToolName, core.UniversalCommandArgs{
		Background: true, Workdir: dir,
		Command: []string{"sh", "-c", `trap 'echo stopped > stopped; echo cleaned; exit 0' TERM; echo partial; sleep 5 & echo ready > ready; wait`},
	}), func() (map[string]any, int) {
		if !waitForFile(t, filepath.Join(dir, "ready"), 2*time.Second) {
			t.Error("job did not start")
		}
		return map[string]any{"role": "assistant", "content": "early reply"}, 200
	})
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	t.Cleanup(cancel)
	args := completionArgs(t, m.server.URL, m.dir, false, false, "-chat-completions", "-log-dir", t.TempDir(), "-tool", "-tool-auto-approve")
	cmd := exec.CommandContext(ctx, m.bin, append(args, flags...)...)
	cmd.Stdin = strings.NewReader("run the job\n")
	t.Cleanup(func() {
		if cmd.Process != nil && cmd.ProcessState == nil {
			_ = cmd.Process.Signal(syscall.SIGTERM)
			_ = cmd.Wait()
		}
	})
	return m, cmd, filepath.Join(dir, "stopped")
}

func TestBackgroundTerminationDuringAutomaticWait(t *testing.T) {
	for _, sig := range []syscall.Signal{syscall.SIGHUP, syscall.SIGQUIT, syscall.SIGINT, syscall.SIGTERM} {
		t.Run(sig.String(), func(t *testing.T) {
			m, cmd, stopped := backgroundWaitCommand(t)
			var stderr syncBuffer
			cmd.Stderr = &stderr
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			waitForOutput(t, &stderr, "Waiting for background jobs")
			if err := cmd.Process.Signal(sig); err != nil {
				t.Fatal(err)
			}
			if err := cmd.Wait(); err == nil || cmd.ProcessState.ExitCode() != exitInterrupted || m.requests() != 2 {
				t.Fatalf("exit=%v requests=%d", err, m.requests())
			}
			if _, err := os.Stat(stopped); err != nil {
				t.Fatal("job missed termination", err)
			}
		})
	}
}

func TestBackgroundOutputPipeClosed(t *testing.T) {
	for _, mode := range []string{"-repl=false", "-repl"} {
		t.Run(mode, func(t *testing.T) {
			m, cmd, stopped := backgroundWaitCommand(t, mode)
			reader, writer, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			reader.Close()
			defer writer.Close()
			cmd.Stdout = writer
			if err := cmd.Run(); err == nil || m.requests() != 2 {
				t.Fatalf("exit=%v requests=%d", err, m.requests())
			}
			if _, err := os.Stat(stopped); err != nil {
				t.Fatal("job survived closed pipe", err)
			}
		})
	}
}

func TestCommandClosingStdinDoesNotCancelTurn(t *testing.T) {
	m := newMatrix(t)
	input := strings.Repeat("x", 256<<10)
	m.replies = append(m.replies, jobReply("close", core.UniversalCommandToolName, core.UniversalCommandArgs{
		Command: []string{"true"}, Stdin: &input,
	}))
	m.ok("run", "-tool", "-tool-auto-approve", "-context-policy", "full")
	requireContains(t, m.last(), "exit 0")
}

func TestBackgroundInterruptDuringWaitKeepsOutput(t *testing.T) {
	m, cmd, stopped := backgroundWaitCommand(t)
	m.replies[1] = jobReply("collect", core.JobControlToolName, map[string]any{"id": 1, "action": "wait"})
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	// Let both the job and its wait start before interrupting the CLI.
	if !waitForFile(t, filepath.Join(filepath.Dir(stopped), "ready"), 2*time.Second) {
		t.Fatal("job did not start")
	}
	for deadline := time.Now().Add(2 * time.Second); ; {
		started, err := filepath.Glob(filepath.Join(m.dir, ".journal", "*", "*", "started.json"))
		if err != nil || time.Now().After(deadline) {
			t.Fatalf("wait did not start: %v", err)
		}
		if len(started) == 2 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := cmd.Process.Signal(syscall.SIGINT); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err == nil || cmd.ProcessState.ExitCode() != exitInterrupted || m.requests() != 2 {
		t.Fatalf("exit=%v requests=%d", err, m.requests())
	}
	_, messages := completionSession(t, m.dir)
	last := messages[len(messages)-1]
	result, ok := last.Blocks[0].(core.ToolResultBlock)
	if !ok || !result.IsError || result.ToolUseID != "collect" || !strings.Contains(result.Content, "partial") || !strings.Contains(result.Content, "cleaned") || !strings.Contains(result.Content, "[lmc] cancelled") {
		t.Fatalf("saved wait: %+v", last.Blocks)
	}
}

func TestBackgroundDiagnosticPipeClosed(t *testing.T) {
	m, cmd, stopped := backgroundWaitCommand(t)
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	defer writer.Close()
	cmd.Stderr = writer
	reply := m.replies[1]
	m.replies[1] = func() (map[string]any, int) {
		answer, status := reply()
		reader.Close() // the job is running and its TERM handler is ready
		return answer, status
	}
	err = cmd.Run()
	if _, statErr := os.Stat(stopped); statErr != nil {
		t.Fatal("job missed cleanup", statErr)
	}
	if err == nil || cmd.ProcessState.ExitCode() != exitError || m.requests() != 2 {
		t.Fatalf("exit=%v requests=%d", err, m.requests())
	}
}
