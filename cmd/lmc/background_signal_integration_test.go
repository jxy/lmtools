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

func TestBackgroundTerminationDuringAutomaticWait(t *testing.T) {
	for _, sig := range []syscall.Signal{syscall.SIGHUP, syscall.SIGQUIT, syscall.SIGINT, syscall.SIGTERM} {
		t.Run(sig.String(), func(t *testing.T) {
			m := newMatrix(t)
			dir := t.TempDir()
			m.replies = append(m.replies, jobReply("start", core.UniversalCommandToolName, core.UniversalCommandArgs{
				Background: true, Workdir: dir,
				Command: []string{"sh", "-c", `trap 'echo stopped > stopped; exit 0' TERM; echo ready > ready; sleep 5`},
			}))
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, m.bin, completionArgs(t, m.server.URL, m.dir, false, false, "-chat-completions", "-log-dir", t.TempDir(), "-tool", "-tool-auto-approve")...)
			var stderr syncBuffer
			cmd.Stdin, cmd.Stderr = strings.NewReader("run the job"), &stderr
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			defer func() {
				if cmd.ProcessState == nil {
					_ = cmd.Process.Signal(syscall.SIGTERM)
					_ = cmd.Wait()
				}
			}()
			waitForOutput(t, &stderr, "Waiting for background jobs")
			if !waitForFile(t, filepath.Join(dir, "ready"), 2*time.Second) {
				t.Fatal("job did not start")
			}
			if err := cmd.Process.Signal(sig); err != nil {
				t.Fatal(err)
			}
			err := cmd.Wait()
			if err == nil || cmd.ProcessState.ExitCode() != exitInterrupted || m.requests() != 2 {
				t.Fatalf("exit=%v requests=%d", err, m.requests())
			}
			if _, err := os.Stat(filepath.Join(dir, "stopped")); err != nil {
				t.Fatal("job missed termination", err)
			}
		})
	}
}
