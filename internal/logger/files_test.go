package logger

import (
	"fmt"
	"lmtools/internal/constants"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sync"
	"testing"
	"time"
)

func TestCreateLogFile(t *testing.T) {
	dir := t.TempDir()
	logger := GetLogger()
	f, path, err := logger.CreateLogFile(dir, "test-op")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	defer func() {
		if err := f.Close(); err != nil {
			t.Fatalf("failed to close file: %v", err)
		}
	}()
	if _, err := os.Stat(path); err != nil {
		t.Errorf("file not created: %v", err)
	}
	// Updated pattern to match new filename format with milliseconds and PID
	name := filepath.Base(path)
	re := regexp.MustCompile(`^\d{8}T\d{6}\.\d{3}_test-op_\d+\.log$`)
	if !re.MatchString(name) {
		t.Errorf("filename %q does not match expected pattern", name)
	}
}

func TestCreateLogFilePermissions(t *testing.T) {
	// Skip on Windows as Unix permissions don't apply
	if runtime.GOOS == "windows" {
		t.Skip("Skipping Unix permission test on Windows")
	}

	dir := t.TempDir()
	logger := GetLogger()
	f, path, err := logger.CreateLogFile(dir, "test-perms")
	if err != nil {
		t.Fatalf("CreateLogFile failed: %v", err)
	}
	defer f.Close()

	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("Failed to stat file: %v", err)
	}

	mode := info.Mode().Perm()
	if mode != constants.FilePerm {
		t.Errorf("Expected file permissions 0600, got %04o", mode)
	}
}

func TestConcurrentRequestLogsNeverReplaceABody(t *testing.T) {
	dir := t.TempDir()
	log := &Logger{initialized: true}
	var group sync.WaitGroup
	const n = 150
	for i := range n {
		group.Go(func() {
			if err := log.LogJSON(dir, "context_checkpoint_input", []byte(fmt.Sprint(i))); err != nil {
				t.Error(err)
			}
		})
	}
	group.Wait()
	files, err := filepath.Glob(filepath.Join(dir, "*_context_checkpoint_input_*.json"))
	if err != nil || len(files) != n {
		t.Fatalf("got %d unique logs for %d requests, %v", len(files), n, err)
	}
	seen := map[string]bool{}
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil || seen[string(data)] {
			t.Fatalf("missing or duplicated body %s %v", data, err)
		}
		seen[string(data)] = true
	}
}

func TestLogCollisionAtFixedTime(t *testing.T) {
	for _, ext := range []string{"json", "log"} {
		dir := t.TempDir()
		now := time.Unix(123, 0)
		for _, data := range []string{"first", "second", "third"} {
			f, _, err := createArtifact(dir, "op", ext, now)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := f.WriteString(data); err != nil {
				t.Fatal(err)
			}
			if err := f.Close(); err != nil {
				t.Fatal(err)
			}
		}
		paths, err := filepath.Glob(filepath.Join(dir, "*_op_*."+ext))
		if err != nil || len(paths) != 3 {
			t.Fatal(paths, err)
		}
		for i, want := range []string{"first", "second", "third"} {
			data, err := os.ReadFile(paths[i])
			if err != nil || string(data) != want {
				t.Fatal(paths[i], string(data), err)
			}
		}
	}
}
