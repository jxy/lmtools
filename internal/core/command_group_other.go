//go:build !unix

package core

import (
	"os"
	"os/exec"
)

func isolateCommand(cmd *exec.Cmd, _ bool, _ *bool) func() error { return cmd.Wait }
func exitDescription(s *os.ProcessState) string                  { return s.String() }
