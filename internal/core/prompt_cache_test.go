package core

import (
	"bytes"
	"encoding/json"
	"testing"
)

func TestMessagesCacheControls(t *testing.T) {
	for _, provider := range []string{"anthropic", "argo", "openai"} {
		for _, mode := range []string{"", "off", "auto"} {
			cfg := RequestOptions{Provider: provider, ProviderURL: "http://mock.invalid/v1", Model: "claude-test", ToolEnabled: true, PromptCache: mode}
			history := []TypedMessage{NewTextMessage("user", "u")}
			for round := 0; round < 6; round++ {
				_, body, err := BuildChatRequest(cfg, history, ChatBuildOptions{ToolDefs: AdvertisedTools(cfg)})
				if err != nil {
					t.Fatal(err)
				}
				count := bytes.Count(body, []byte(`"cache_control"`))
				want := 0
				if mode == "auto" && provider != "openai" {
					want = 1
				}
				if count != want {
					t.Fatalf("%s %q %d got %d markers want %d: %s", provider, mode, round, count, want, body)
				}
				var request map[string]any
				if err := json.Unmarshal(body, &request); err != nil {
					t.Fatal(err)
				}
				if (request["cache_control"] != nil) != (provider == "anthropic" && mode == "auto") {
					t.Fatalf("unexpected request marker on %s %q: %s", provider, mode, body)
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

func TestArgoCacheMarkerMovesToToolResult(t *testing.T) {
	cfg := RequestOptions{Provider: "argo", Model: "claude-test", ToolEnabled: true, PromptCache: "auto"}
	history := []TypedMessage{
		NewTextMessage("user", "begin"),
		{Role: "assistant", Blocks: []Block{ToolUseBlock{ID: "id", Name: "ping", Input: json.RawMessage("{}")}}},
		{Role: "user", Blocks: []Block{ToolResultBlock{ToolUseID: "id", Name: "ping", Content: "ok"}}},
	}
	for _, turns := range []int{1, 3} {
		_, body, err := BuildChatRequest(cfg, history[:turns], ChatBuildOptions{ToolDefs: AdvertisedTools(cfg)})
		if err != nil {
			t.Fatal(err)
		}
		var req struct {
			Messages []struct {
				Content []struct {
					Type  string
					Text  string
					Cache map[string]string `json:"cache_control"`
				}
			}
		}
		if err := json.Unmarshal(body, &req); err != nil || len(req.Messages) != turns {
			t.Fatal(err, string(body))
		}
		first, last := req.Messages[0].Content, req.Messages[turns-1].Content
		if len(first) != 1 || first[0].Type != "text" || first[0].Text != "begin" || len(last) != 1 || last[0].Cache["type"] != "ephemeral" ||
			bytes.Count(body, []byte(`"cache_control"`)) != 1 {
			t.Fatal(string(body))
		}
	}
}
