package auth

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestKeyFileReadsTheFileAgainWhenItChanges(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "inference.key")
	write := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	replace := func(content string) {
		t.Helper()
		write("next.key", content)
		if err := os.Rename(filepath.Join(dir, "next.key"), path); err != nil {
			t.Fatal(err)
		}
	}
	var warnings []error
	write("inference.key", "first\n")
	keys, err := OpenKeyFile("openai", path, func(err error) { warnings = append(warnings, err) })
	if err != nil {
		t.Fatal(err)
	}
	check := func(want string, wantWarnings int) {
		t.Helper()
		if got := keys.Key(); got.Value != want || got.Provider != "openai" {
			t.Fatalf("Key() = %+v, want %q", got, want)
		}
		if len(warnings) != wantWarnings {
			t.Fatalf("%d warnings, want %d: %v", len(warnings), wantWarnings, warnings)
		}
	}
	check("first", 0)

	// A rename makes a new file, even with the same size.
	replace("other\n")
	check("other", 0)

	// So does writing in place.
	write("inference.key", "longer key\n")
	check("longer key", 0)

	// A file with no key keeps the last one, and warns once.
	replace("\n")
	check("longer key", 1)
	check("longer key", 1)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	check("longer key", 1)

	// A good file again ends the failure; the next one warns again.
	replace("renewed\n")
	check("renewed", 1)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	check("renewed", 2)
}

func TestOpenKeyFileNeedsAKey(t *testing.T) {
	path := filepath.Join(t.TempDir(), "empty.key")
	if _, err := OpenKeyFile("openai", path, nil); err == nil {
		t.Fatal("OpenKeyFile on a missing file succeeded")
	}
	if err := os.WriteFile(path, []byte(" \n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenKeyFile("openai", path, nil); err == nil {
		t.Fatal("OpenKeyFile on an empty file succeeded")
	}
}

func TestKeyFileConsumesPipeOnlyOnce(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if _, err := w.WriteString("fixture\n"); err != nil {
		t.Fatal(err)
	}
	if err = w.Close(); err != nil {
		t.Fatal(err)
	}
	path := fmt.Sprintf("/dev/fd/%d", r.Fd())
	k, err := OpenKeyFile("argo", path, func(err error) { t.Errorf("retried consumed pipe: %v", err) })
	if err != nil {
		if os.IsNotExist(err) {
			t.Skip("no /dev/fd")
		}
		t.Fatal(err)
	}
	if err = r.Close(); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if k.Key().Value != "fixture" {
			t.Fatal("lost credential")
		}
	}
}

func TestBoundedKeyRotation(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "credential")
	write := func(s string) {
		t.Helper()
		next := filepath.Join(dir, "next")
		if err := os.WriteFile(next, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(next, path); err != nil {
			t.Fatal(err)
		}
	}
	write("initial\n")
	warnings := 0
	file, err := OpenKeyFile("argo", path, func(err error) {
		if strings.Contains(err.Error(), "sensitive") {
			t.Fatal("credential in warning")
		}
		warnings++
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, value := range []string{"sensitive\nsecond", "sensitive\x00value", "sensitive\tvalue", strings.Repeat("x", 65537)} {
		write(value)
		if _, err = ReadKeyFile(path); err == nil {
			t.Error("accepted invalid credential")
		}
		if file.Key().Value != "initial" {
			t.Error("bad reload replaced valid credential")
		}
	}
	write("new")
	if file.Key().Value != "new" || warnings != 1 {
		t.Fatal("wrong reload or warning count", warnings)
	}
	write(strings.Repeat("y", 65536))
	if got, err := ReadKeyFile(path); err != nil || len(got) != 65536 {
		t.Fatal("boundary", err)
	}
}
