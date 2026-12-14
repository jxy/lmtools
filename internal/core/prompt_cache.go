package core

// Only mutate freshly rendered Messages values. Never change stored
// blocks, signed thinking, or the system text to mark a breakpoint.
func applyPromptCache(req map[string]any, mode string) {
	if mode == "" || mode == "off" {
		return
	}
	marker := map[string]string{"type": "ephemeral"}
	if mode == "1h" {
		marker["ttl"] = "1h"
	}
	if mode != "block" {
		req["cache_control"] = marker
	}
	if mode != "block" && mode != "previous" {
		return
	}
	messages, _ := req["messages"].([]any)
	var ends []map[string]any
	for _, raw := range messages {
		m, ok := raw.(map[string]any)
		if !ok || m["role"] != "user" && m["role"] != RoleUser {
			continue
		}
		// Use a stable representation in later rounds, when a user message
		// that had a marker no longer has one.
		if text, ok := m["content"].(string); ok {
			m["content"] = []any{map[string]any{"type": "text", "text": text}}
		}
		blocks, _ := m["content"].([]any)
		if len(blocks) == 0 {
			continue
		}
		b, _ := blocks[len(blocks)-1].(map[string]any)
		if b != nil {
			ends = append(ends, b)
		}
	}
	i := len(ends) - 1
	if mode == "previous" {
		i--
	}
	if i >= 0 {
		ends[i]["cache_control"] = marker
	}
}
