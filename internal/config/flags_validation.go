package config

import (
	"encoding/json"
	"flag"
	"fmt"
	"lmtools/internal/auth"
	"lmtools/internal/core"
	"lmtools/internal/prompts"
	"lmtools/internal/providerconfig"
	"lmtools/internal/providers"
	"os"
	"strings"
)

type explicitFlagState struct {
	noSession bool
}

func applyExplicitFlags(fs *flag.FlagSet, cfg *Config) explicitFlagState {
	var explicit explicitFlagState

	fs.Visit(func(f *flag.Flag) {
		if f.Name == "no-session" {
			explicit.noSession = true
		}
	})

	return explicit
}

// validateSystemFlags refuses -builtin-system beside -system, an empty
// -system included, since the two select different prompts.
func validateSystemFlags(fs *flag.FlagSet, cfg Config) error {
	if cfg.BuiltinSystem && explicitFlags(fs)["system"] {
		return fmt.Errorf("invalid flag combination: -builtin-system restores the built-in system prompt, and -system sets a custom one; use one of them")
	}
	return nil
}

func applyEmbedModeDefaults(cfg *Config, explicit explicitFlagState) error {
	if cfg.Embed && explicit.noSession && !cfg.NoSession {
		return fmt.Errorf("invalid flag combination: embed mode requires sessions to be disabled. Remove -no-session=false or use chat mode instead")
	}

	if cfg.Embed && !explicit.noSession {
		cfg.NoSession = true
	}

	return nil
}

// validateREPLFlags refuses what -repl cannot do: a mode that sends no chat
// turn, or a run without a session to hold the conversation, which a loop
// does not support yet. It runs before embed mode turns sessions off, so
// -repl -embed names -embed.
func validateREPLFlags(cfg Config) error {
	if !cfg.REPL {
		return nil
	}
	for _, flag := range []struct {
		name string
		set  bool
	}{
		{"-embed", cfg.Embed},
		{"-print-curl", cfg.PrintCurl},
		{"-show-sessions", cfg.ShowSessions},
		{"-show", cfg.Show != ""},
		{"-delete", cfg.Delete != ""},
		{"-list-models", cfg.ListModels},
		{"-no-session", cfg.NoSession},
	} {
		if flag.set {
			return fmt.Errorf("invalid flag combination: -repl cannot be used with %s", flag.name)
		}
	}
	return nil
}

// applyModeDefaults sets the modes a chat runs in unless a flag turns them
// off: streaming, the thinking display, and the Responses API where the
// provider has one. Embed mode and -show send no chat, so they do not
// stream, and embed mode has no Responses route. A flag that turns off a
// mode that is already off changes nothing and is accepted.
func applyModeDefaults(cfg *Config) {
	cfg.StreamChat = !cfg.NoStream && !cfg.Embed && cfg.Show == ""
	cfg.ShowThinking = !cfg.HideThinking
	cfg.OpenAIResponses = !cfg.ChatCompletions && !cfg.Embed && providerconfig.ResponsesAPIAvailable(cfg.Provider, cfg.ArgoLegacy)
}

func validateModeFlagCombinations(cfg Config) error {
	if cfg.Embed && cfg.EnableTool {
		return fmt.Errorf(prompts.ErrEmbedWithTool)
	}
	if cfg.Embed && cfg.Resume != "" {
		return fmt.Errorf(prompts.ErrEmbedWithSession)
	}
	return nil
}

func validateOutputFlags(cfg *Config) error {
	if cfg.JSONMode && cfg.JSONSchemaPath != "" {
		return fmt.Errorf("invalid flag combination: -json and -json-schema cannot be used together")
	}

	if cfg.Embed && (cfg.Effort != "" || cfg.ReasoningMode != "" || cfg.ReasoningContext != "" || cfg.JSONMode || cfg.JSONSchemaPath != "") {
		return fmt.Errorf("invalid flag combination: -effort, -reasoning-mode, -reasoning-context, -json, and -json-schema are only supported in chat mode")
	}
	if cfg.Effort != "" && !isValidEffortFlag(cfg.Effort) {
		return fmt.Errorf("-effort must be one of: none, minimal, low, medium, high, xhigh, max")
	}

	if cfg.ReasoningMode != "" && !isValidReasoningModeFlag(cfg.ReasoningMode) {
		return fmt.Errorf("-reasoning-mode must be one of: standard, pro")
	}

	if cfg.ReasoningContext != "" && !isValidReasoningContextFlag(cfg.ReasoningContext) {
		return fmt.Errorf("-reasoning-context must be one of: auto, current_turn, all_turns")
	}

	if cfg.JSONSchemaPath == "" {
		return nil
	}

	data, err := os.ReadFile(cfg.JSONSchemaPath)
	if err != nil {
		return fmt.Errorf("read -json-schema file: %w", err)
	}
	if !json.Valid(data) {
		return fmt.Errorf("-json-schema file must contain valid JSON")
	}
	var schema map[string]json.RawMessage
	if err := json.Unmarshal(data, &schema); err != nil {
		return fmt.Errorf("-json-schema file must contain a JSON object: %w", err)
	}
	if schema == nil {
		return fmt.Errorf("-json-schema file must contain a JSON object")
	}
	cfg.JSONSchema = append(cfg.JSONSchema[:0], data...)
	return nil
}

func isValidEffortFlag(value string) bool {
	return core.NormalizeEffort(value) != ""
}

func isValidReasoningModeFlag(value string) bool {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "standard", "pro":
		return true
	default:
		return false
	}
}

func isValidReasoningContextFlag(value string) bool {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "auto", "current_turn", "all_turns":
		return true
	default:
		return false
	}
}

func validateSessionFlagCombinations(cfg Config) error {
	if cfg.ShowSessions && (cfg.Resume != "" || cfg.NoSession || cfg.Delete != "" || cfg.Show != "") {
		return fmt.Errorf("invalid flag combination: -show-sessions cannot be used with other session flags")
	}

	if cfg.Delete != "" && (cfg.Resume != "" || cfg.NoSession || cfg.Show != "") {
		return fmt.Errorf("invalid flag combination: -delete cannot be used with other session flags")
	}

	if cfg.Show != "" && (cfg.Resume != "" || cfg.Delete != "" || cfg.ShowSessions || cfg.NoSession || cfg.Embed) {
		return fmt.Errorf("invalid flag combination: -show cannot be used with other session or operation flags")
	}

	if cfg.NoSession && cfg.Resume != "" {
		return fmt.Errorf("invalid flag combination: -no-session cannot be used with -resume")
	}

	return nil
}

func validateProviderCredentials(cfg Config) error {
	if cfg.ShowSessions || cfg.Delete != "" || cfg.Show != "" || cfg.ListModels {
		return nil
	}

	return cfg.ValidateCredentials(providers.ValidationSurfaceCLI, auth.ProviderKeySet{})
}

func validateToolFlags(cfg Config) error {
	switch cfg.RoundInfo {
	case "", "full", "brief", "off":
	default:
		return fmt.Errorf("invalid -round-info %q: use full, brief or off", cfg.RoundInfo)
	}
	switch cfg.PromptCache {
	case "", "auto", "off", "block", "previous", "1h":
	default:
		return fmt.Errorf("invalid -prompt-cache %q: use auto, off, block, previous or 1h", cfg.PromptCache)
	}
	if cfg.EnableTool && cfg.ToolNonInteractive && !cfg.ToolAutoApprove && cfg.ToolWhitelist == "" {
		return fmt.Errorf("tool-non-interactive requires either -tool-auto-approve or a -tool-whitelist file")
	}

	if cfg.ToolShownBytes < 0 || cfg.ToolShownBytes > core.MaxToolOutputBytes {
		return fmt.Errorf("-tool-shown-bytes must be between 0 and %d", core.MaxToolOutputBytes)
	}
	return validateToolMaxOutputBytes(cfg.ToolMaxOutputBytes)
}

// validateToolMaxOutputBytes refuses a capture limit the run would not use.
// core.RequestOptions.GetToolMaxOutputBytes rewrites what it cannot honor — a
// non-positive value becomes the default and anything above the ceiling is
// clamped — so `-tool-max-output-bytes -1` captured 1MiB and
// `-tool-max-output-bytes 500000000` captured 100MiB, each without a word about
// it. A flag that reports a number back to nobody and then uses a different one
// is a flag the operator cannot reason about, and the model plans its next
// command against the limit that actually applied.
//
// The ceiling is core.MaxToolOutputBytes, the same constant
// GetToolMaxOutputBytes clamps to, so the range checked here is the range the
// run honors.
func validateToolMaxOutputBytes(configured int) error {
	// Zero is how every tool limit spells "use the package default", alongside
	// -tool-timeout 0s, -max-tool-rounds 0, and -max-tool-parallel 0.
	if configured == 0 {
		return nil
	}
	if configured < 0 || configured > core.MaxToolOutputBytes {
		return fmt.Errorf("-tool-max-output-bytes %d is out of range: use 0 for the %s default, or a value from 1 to %d (%s)",
			configured, core.FormatByteCount(core.DefaultMaxOutputSize),
			core.MaxToolOutputBytes, core.FormatByteCount(core.MaxToolOutputBytes))
	}
	return nil
}
