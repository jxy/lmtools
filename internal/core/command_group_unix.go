//go:build unix

package core

import (
	"errors"
	"fmt"
	"lmtools/internal/processwait"
	"os"
	"os/exec"
	"sync"
	"syscall"
)

// Keep the leader's PID reserved through the last group signal. Once
// Cmd.Wait reaps it, that number may already belong to another group.
func isolateCommand(cmd *exec.Cmd, background bool, signalled *bool) func() error {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if !processwait.Supported {
		return cmd.Wait
	}

	var mu sync.Mutex
	reaping := false
	cmd.Cancel = func() error {
		mu.Lock()
		defer mu.Unlock()
		if reaping {
			return os.ErrProcessDone
		}
		if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM); err != nil {
			if errors.Is(err, syscall.ESRCH) {
				return os.ErrProcessDone
			}
			return err
		}
		*signalled = true
		return nil
	}

	return func() error {
		// CommandContext's WaitDelay kills a leader that ignores TERM.
		// Once it exits, close out the rest of a managed or cancelled group.
		group := -cmd.Process.Pid
		_, err := processwait.WaitUnreaped(cmd.Process.Pid)
		mu.Lock()
		reaping = true
		cleanup := err == nil && (background || *signalled)
		if cleanup {
			err = syscall.Kill(group, syscall.SIGKILL)
		}
		mu.Unlock()
		runErr := cmd.Wait()
		// Darwin can return EPERM when only the zombie leader remains.
		// After reaping, only probe for absence. Never send another signal.
		if cleanup && (err == syscall.ESRCH || (err == syscall.EPERM && syscall.Kill(group, 0) == syscall.ESRCH)) {
			return runErr
		}
		if err != nil {
			return errors.Join(runErr, fmt.Errorf("finish command group: %w", err))
		}
		return runErr
	}
}

func exitDescription(s *os.ProcessState) string {
	if status, ok := s.Sys().(syscall.WaitStatus); ok && status.Signaled() {
		return "signal " + status.Signal().String()
	}
	return s.String()
}
