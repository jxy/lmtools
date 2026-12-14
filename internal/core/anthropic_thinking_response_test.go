package core

import (
	"encoding/json"
	"testing"
)

func TestParseAnthropicAdaptiveThinkingResponse(t *testing.T) {
	body := []byte(`{
		"id":"msg_1",
		"type":"message",
		"role":"assistant",
		"model":"claude-opus-4-7",
		"content":[
			{"type":"thinking","thinking":"Use the Euclidean algorithm.","signature":"sig_json"},
			{"type":"text","text":"The answer is 21."}
		]
	}`)

	response, err := parseAnthropicResponse(body, false)
	if err != nil {
		t.Fatalf("parseAnthropicResponse() error = %v", err)
	}
	if response.Text != "The answer is 21." {
		t.Fatalf("Text = %q, want final answer only", response.Text)
	}
	if len(response.Blocks) != 2 {
		t.Fatalf("Blocks = %#v, want thinking plus text", response.Blocks)
	}
	reasoning, ok := response.Blocks[0].(ReasoningBlock)
	if !ok {
		t.Fatalf("Blocks[0] = %T, want ReasoningBlock", response.Blocks[0])
	}
	if reasoning.Provider != "anthropic" || reasoning.Type != "thinking" || reasoning.Text != "Use the Euclidean algorithm." || reasoning.Signature != "sig_json" {
		t.Fatalf("reasoning = %#v", reasoning)
	}
	var raw map[string]interface{}
	if err := json.Unmarshal(reasoning.Raw, &raw); err != nil {
		t.Fatalf("unmarshal reasoning.Raw: %v", err)
	}
	if raw["thinking"] != "Use the Euclidean algorithm." || raw["signature"] != "sig_json" {
		t.Fatalf("reasoning.Raw = %#v, want original thinking block", raw)
	}
}

func TestBufferedMessagesToolCompletion(t *testing.T) {
	const block = `{"type":"tool_use","id":"t","name":"ping","input":{}}`
	for _, reason := range []string{"max_tokens", "model_context_window_exceeded", "refusal", "tool_use"} {
		body := []byte(`{"content":[{"type":"text","text":"partial"},` + block + `],"stop_reason":"` + reason + `"}`)
		reply, err := parseAnthropicResponse(body, false)
		if err != nil {
			t.Fatalf("%s: %v", reason, err)
		}
		if reason == "tool_use" {
			if len(reply.ToolCalls) != 1 || reply.IncompleteReason != "" {
				t.Fatalf("%s: %#v", reason, reply)
			}
		} else if len(reply.ToolCalls) != 0 || len(reply.Blocks) != 1 || reply.Text != "partial" || ValidateResponse(RequestOptions{}, reply) == nil {
			t.Fatalf("%s released an unfinished tool or lost the text: %#v", reason, reply)
		}
	}
	for _, content := range []string{block + "," + block, `{"type":"tool_use","id":"t","name":"ping","input":null}`, `{"type":"tool_use","id":"t","name":"ping"}`} {
		if _, err := parseAnthropicResponse([]byte(`{"content":[`+content+`],"stop_reason":"tool_use"}`), false); err == nil {
			t.Errorf("accepted malformed batch %s", content)
		}
	}
}
