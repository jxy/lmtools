//go:build unix

package core

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
	"time"
)

// Separate the command from the approval terminal. Group signals reach
// children that inherit the pipes, including when the parent exits first.
func isolateCommand(cmd *exec.Cmd, signalled *bool) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.Cancel = func() error {
		if err := cmd.Process.Signal(syscall.Signal(0)); err != nil {
			return err
		}
		group := -cmd.Process.Pid
		if err := syscall.Kill(group, syscall.SIGTERM); err != nil {
			if errors.Is(err, syscall.ESRCH) {
				return os.ErrProcessDone
			}
			return err
		}
		*signalled = true
		deadline := time.Now().Add(CommandWaitDelay)
		for syscall.Kill(group, 0) == nil {
			if time.Now().After(deadline) {
				if err := syscall.Kill(group, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
					return err
				}
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		return nil
	}
}

func exitDescription(s *os.ProcessState) string {
	if status, ok := s.Sys().(syscall.WaitStatus); ok && status.Signaled() {
		return "signal " + status.Signal().String()
	}
	return s.String()
}
