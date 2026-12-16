package core

func applyPromptCache(req map[string]any, mode string) {
	switch mode {
	case "auto":
		req["cache_control"] = map[string]string{"type": "ephemeral"}
	case "block":
		// Keep earlier user turns in the same shape when the marker moves.
		// Only the freshly rendered request changes.
		var last map[string]any
		messages, _ := req["messages"].([]any)
		for _, raw := range messages {
			msg, _ := raw.(map[string]any)
			if msg["role"] != string(RoleUser) {
				continue
			}
			if text, ok := msg["content"].(string); ok {
				msg["content"] = []any{map[string]any{"type": "text", "text": text}}
			}
			if blocks, _ := msg["content"].([]any); len(blocks) > 0 {
				last, _ = blocks[len(blocks)-1].(map[string]any)
			}
		}
		if last != nil {
			last["cache_control"] = map[string]string{"type": "ephemeral"}
		}
	}
}
