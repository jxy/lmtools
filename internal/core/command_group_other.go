//go:build !unix

package core

import (
	"os"
	"os/exec"
)

func isolateCommand(*exec.Cmd)                  {}
func exitDescription(s *os.ProcessState) string { return s.String() }
