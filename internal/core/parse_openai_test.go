package core

import "testing"

func TestParseOpenAIResponseWithTools_NormalizesJSONStringArguments(t *testing.T) {
	data := []byte(`{
		"choices": [
			{
				"message": {
					"content": "Checking weather",
					"tool_calls": [
						{
							"id": "call_1",
							"type": "function",
							"function": {
								"name": "get_weather",
								"arguments": "{\"location\":\"Chicago\"}"
							}
						}
					]
				}
			}
		]
	}`)

	text, toolCalls, err := parseOpenAIResponseWithTools(data, false)
	if err != nil {
		t.Fatalf("parseOpenAIResponseWithTools() error = %v", err)
	}
	if text != "Checking weather" {
		t.Fatalf("text = %q, want %q", text, "Checking weather")
	}
	if len(toolCalls) != 1 {
		t.Fatalf("len(toolCalls) = %d, want 1", len(toolCalls))
	}
	if string(toolCalls[0].Args) != `{"location":"Chicago"}` {
		t.Fatalf("toolCalls[0].Args = %q, want raw JSON object", string(toolCalls[0].Args))
	}
}

func TestChatRefusalText(t *testing.T) {
	const reply = "Cannot help."
	for _, message := range []string{
		`{"content":null,"refusal":"Cannot help."}`,
		`{"content":[{"type":"refusal","refusal":"Cannot help."}]}`,
		`{"content":"Cannot help.","refusal":"Cannot help."}`,
	} {
		got, err := parseOpenAIResponseDetailed([]byte(`{"choices":[{"message":`+message+`,"finish_reason":"stop"}]}`), false)
		if err != nil || got.Text != reply || len(got.Blocks) != 1 || got.Blocks[0] != (TextBlock{Text: reply}) || got.IncompleteReason != "" {
			t.Errorf("buffered response %+v, %v", got, err)
		}
	}
	stream := "data: " + `{"choices":[{"index":0,"delta":{"refusal":"Cannot "}}]}` + "\n\n" +
		"data: " + `{"choices":[{"index":0,"delta":{"refusal":"help."},"finish_reason":"stop"}]}` + "\n\ndata: [DONE]\n\n"
	got, _, err := parseOpenAIChatFixtureStream(t, []byte(stream))
	if err != nil || got.Text != reply || openAIChatContentText(got.Blocks) != reply || got.IncompleteReason != "" {
		t.Fatalf("streamed response %+v, %v", got, err)
	}
}
