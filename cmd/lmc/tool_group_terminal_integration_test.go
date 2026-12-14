//go:build integration && (darwin || freebsd || linux)

package main

import (
	"bytes"
	"io"
	"lmtools/internal/mockserver"
	"lmtools/internal/ptytest"
	"net/http"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

func TestTerminalToolProcessGroup(t *testing.T) {
	for _, interrupt := range []bool{false, true} {
		name := "terminal_access"
		if interrupt {
			name = "interrupt"
		}
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			ready, survived := filepath.Join(dir, "started"), filepath.Join(dir, "alive")
			var requests atomic.Int32
			server := mockserver.NewMockServer(mockserver.WithResponseFunc(func(req *http.Request) (interface{}, int, error) {
				n := requests.Add(1)
				if n == 1 {
					if interrupt {
						return toolCallResponse("sh", "-c", `(touch "$1"; sleep 1; touch "$2") & wait`, "sh", ready, survived), http.StatusOK, nil
					}
					return toolCallResponse("sh", "-c", `if read -r answer </dev/tty; then exit 0; fi; echo unavailable; exit 1`), http.StatusOK, nil
				}
				if !interrupt && n == 2 {
					raw, _ := io.ReadAll(req.Body)
					if !bytes.Contains(raw, []byte("exit 1 in ")) || !bytes.Contains(raw, []byte("unavailable")) {
						t.Error("command failed to report /dev/tty as unavailable", string(raw))
					}
					return openAITextResponse("tool finished"), http.StatusOK, nil
				}
				return openAITextResponse("prompt still works"), http.StatusOK, nil
			}))
			defer server.Close()
			r := startREPLUnderTerminal(t, server.URL(), nil, "-tool", "-tool-auto-approve", "-tool-timeout", "8s")
			r.expect(t, freshPrompt)
			r.typeKeys(t, "run it\n")
			if interrupt {
				for deadline := time.Now().Add(10 * time.Second); ; {
					if _, err := os.Stat(ready); err == nil {
						break
					}
					if time.Now().After(deadline) {
						t.Fatal(r.screen.String())
					}
					time.Sleep(10 * time.Millisecond)
				}
				r.typeKeys(t, ptytest.Interrupt)
				r.expect(t, "Turn cancelled")
				time.Sleep(1100 * time.Millisecond)
				if _, err := os.Stat(survived); !os.IsNotExist(err) {
					t.Fatalf("child survived interrupt: %v", err)
				}
			} else {
				r.expect(t, "tool finished")
				if requests.Load() != 2 {
					t.Fatal(r.screen.String())
				}
			}
			r.typeKeys(t, "another question\n")
			r.expect(t, "prompt still works")
			r.typeKeys(t, "/exit\n")
			if code := r.wait(t); code != 0 {
				t.Fatal(code, r.screen.String())
			}
		})
	}
}
