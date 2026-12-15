package session

import (
	"lmtools/internal/core"
	"os"
	"strings"
	"testing"
)

func TestParallelCaptureFilesBelongToInvocation(t *testing.T) {
	s := newStore(t)
	calls := []core.ToolCall{{ID: "a", Name: "universal_command", Args: []byte(`{"command":["printf","a%040000dz","0"]}`)}, {ID: "b", Name: "universal_command", Args: []byte(`{"command":["printf","b%040000dy","0"]}`)}}
	core.AssignInvocationIDs(calls)
	claim, err := s.Journal().Claim(calls)
	if err != nil {
		t.Fatal(err)
	}
	e, err := core.NewExecutor(core.RequestOptions{ToolAutoApprove: true}, nil, nil)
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
		if err != nil || string(raw) != calls[i].ID+strings.Repeat("0", 40000)+[]string{"z", "y"}[i] {
			t.Fatalf("capture %d: %d bytes, %v", i, len(raw), err)
		}
	}
}
