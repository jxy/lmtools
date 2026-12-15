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
