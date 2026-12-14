//go:build integration && (darwin || freebsd || linux)

package main

import (
	"fmt"
	"lmtools/internal/mockserver"
	"net/http"
	"sync/atomic"
	"testing"
	"time"
)

func TestTerminalRoundLimitRecovery(t *testing.T) {
	for _, limit := range []int{5, 64} {
		t.Run(fmt.Sprint(limit), func(t *testing.T) {
			var calls atomic.Int32
			server := mockserver.NewMockServer(mockserver.WithResponseFunc(func(*http.Request) (interface{}, int, error) {
				if int(calls.Add(1)) > limit+1 {
					return openAITextResponse("unexpected extra round"), http.StatusOK, nil
				}
				return toolCallResponse("echo", "ok"), http.StatusOK, nil
			}))
			defer server.Close()
			flags := []string{"-tool", "-tool-auto-approve"}
			if limit != 64 {
				flags = append(flags, "-max-tool-rounds", fmt.Sprint(limit))
			}
			r := startREPLUnderTerminal(t, server.URL(), nil, flags...)
			r.expect(t, freshPrompt)
			r.typeKeys(t, "begin\n")
			if err := r.screen.Expect(fmt.Sprintf("Tool-call round limit reached (%d)", limit), time.Minute); err != nil {
				t.Fatal(err)
			}
			r.typeKeys(t, "n\n")
			r.expect(t, "-resume ")
			if int(calls.Load()) != limit+1 {
				t.Fatalf("requests %d", calls.Load())
			}
			r.typeKeys(t, "/exit\n")
			if code := r.wait(t); code != 0 {
				t.Fatal(code, r.screen.String())
			}
		})
	}
}
