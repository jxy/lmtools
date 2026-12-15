package core

func applyPromptCache(req map[string]any, mode string) {
	if mode == "auto" {
		req["cache_control"] = map[string]string{"type": "ephemeral"}
	}
}
