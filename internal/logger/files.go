package logger

import (
	"fmt"
	"lmtools/internal/constants"
	"lmtools/internal/errors"
	"os"
	"path/filepath"
	"time"
)

// createLogFile creates a log file with a timestamp (internal helper)
func createLogFile(dir, operation string) (*os.File, string, error) {
	return createArtifact(dir, operation, "log", time.Now())
}

// An operation can run more than once in the same clock tick. Reserve the
// name atomically, including after a restart that reuses a PID. Preserve
// the operation and extension used to discover request and stream files.
func createArtifact(dir, operation, extension string, now time.Time) (*os.File, string, error) {
	if err := os.MkdirAll(dir, constants.DirPerm); err != nil {
		return nil, "", errors.WrapError("create log directory", err)
	}
	layout := "20060102T150405.000"
	if extension == "json" {
		layout = "20060102T150405.000000000"
	}
	stem := fmt.Sprintf("%s_%s_%d", now.Format(layout), sanitizeOp(operation), os.Getpid())
	for i := 0; ; i++ {
		suffix := ""
		if i > 0 {
			suffix = fmt.Sprintf("_%09d", i)
		}
		path := filepath.Join(dir, stem+suffix+"."+extension)
		f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_EXCL, constants.FilePerm)
		if os.IsExist(err) {
			continue
		}
		if err != nil {
			return nil, "", fmt.Errorf("failed to create log file: %w", err)
		}
		return f, path, nil
	}
}
