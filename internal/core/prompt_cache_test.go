package core

import (
	"bytes"
	"encoding/json"
	"fmt"
	"testing"
)

func TestMessagesCacheControls(t *testing.T) {
	for _, provider := range []string{"anthropic", "argo", "openai"} {
		for _, mode := range []string{"", "off", "block", "previous", "1h"} {
			cfg := RequestOptions{Provider: provider, ProviderURL: "http://mock.invalid/v1", Model: "claude-test", ToolEnabled: true, PromptCache: mode}
			history := []TypedMessage{NewTextMessage("user", "u")}
			for round := 0; round < 6; round++ {
				_, body, err := BuildChatRequest(cfg, history, ChatBuildOptions{ToolDefs: AdvertisedTools(cfg)})
				if err != nil {
					t.Fatal(err)
				}
				count := bytes.Count(body, []byte(`"cache_control"`))
				want := 1
				if mode == "previous" && round > 0 {
					want = 2
				}
				if mode == "off" || provider == "openai" {
					want = 0
				}
				if count != want {
					t.Fatalf("%s %q %d got %d markers want %d: %s", provider, mode, round, count, want, body)
				}
				if mode == "1h" && want > 0 && !bytes.Contains(body, []byte(`"ttl":"1h"`)) {
					t.Fatal(string(body))
				}
				var request map[string]any
				if err := json.Unmarshal(body, &request); err != nil {
					t.Fatal(err)
				}
				history = append(history, NewTextMessage("assistant", "ack"), NewTextMessage("user", "more"))
			}
			cfg.ToolEnabled = false
			_, body, err := BuildRequest(cfg, "single")
			if err != nil || bytes.Contains(body, []byte("cache_control")) {
				t.Fatal(err, string(body))
			}
		}
	}
}

func TestPreviousBreakpointPrecedesParallelBatch(t *testing.T) {
	cfg := RequestOptions{Provider: "anthropic", ProviderURL: "http://mock.invalid/v1", Model: "claude-test", ToolEnabled: true, PromptCache: "previous"}
	var calls, results []Block
	for i := range 24 {
		id := fmt.Sprint(i)
		calls = append(calls, ToolUseBlock{ID: id, Name: "ping", Input: json.RawMessage("{}")})
		results = append(results, ToolResultBlock{ToolUseID: id, Name: "ping", Content: "ok"})
	}
	_, body, err := BuildChatRequest(cfg, []TypedMessage{NewTextMessage("user", "begin"), {Role: "assistant", Blocks: calls}, {Role: "user", Blocks: results}}, ChatBuildOptions{ToolDefs: AdvertisedTools(cfg)})
	if err != nil {
		t.Fatal(err)
	}
	var req struct {
		Messages []struct{ Content json.RawMessage }
	}
	if err = json.Unmarshal(body, &req); err != nil || len(req.Messages) != 3 || !bytes.Contains(req.Messages[0].Content, []byte("cache_control")) || bytes.Count(body, []byte("cache_control")) != 2 {
		t.Fatal(err, string(body))
	}
}
