package session

import (
	"lmtools/internal/core"
	"os"
	"strings"
	"testing"
)

func TestParallelCaptureFilesBelongToInvocation(t *testing.T) {
	s := newStore(t)
	calls := []core.ToolCall{{ID: "a", Name: "universal_command", Args: []byte(`{"command":["printf","a123456789z"]}`)}, {ID: "b", Name: "universal_command", Args: []byte(`{"command":["printf","b123456789y"]}`)}}
	core.AssignInvocationIDs(calls)
	claim, err := s.Journal().Claim(calls)
	if err != nil {
		t.Fatal(err)
	}
	e, err := core.NewExecutor(core.RequestOptions{ToolAutoApprove: true, ToolShownBytes: 6}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	e.SetRecorder(claim)
	results := e.ExecuteParallel(t.Context(), calls, core.TestToolUI{})
	claim.Release()
	for i, r := range results {
		if r.Capture == nil || !strings.Contains(r.Capture.Path, calls[i].InvocationID) {
			t.Fatalf("missing capture: %+v", r)
		}
		raw, err := os.ReadFile(r.Capture.Path)
		if err != nil || string(raw) != []string{"a123456789z", "b123456789y"}[i] {
			t.Fatalf("%s %v", raw, err)
		}
	}
}
