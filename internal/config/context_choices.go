package config

import (
	"flag"
	"fmt"
	"lmtools/internal/contextcfg"
)

type contextChoices struct{ PromptCache string }

func registerContextChoices(fs *flag.FlagSet, c *Config) {
	s := &c.Context.Settings
	fs.Func("prompt-cache", "Messages prompt caching (auto, off, default off)", func(mode string) error {
		switch mode {
		case "auto", "off":
			c.PromptCache = mode
			return nil
		}
		return fmt.Errorf("invalid -prompt-cache %q: use auto, off", mode)
	})

	fs.StringVar(&s.Policy, "context-policy", "", "session context: full or handoff")
	fs.StringVar(&s.View, "notebook-view", "", "notebook view at a window boundary: catalog (default) or tools alone")
	fs.Func("context-format", "compatibility spelling for the prose checkpoint writer", func(value string) error {
		if value != "prose" && value != "" {
			return fmt.Errorf("format %q requires an executable from lmc-context-bench", value)
		}
		s.Format = value
		return nil
	})
}

// Benchmark builds replace this file with the experimental flag choices.
// Shared schema and session validation still run in both executables.
func validateContextChoices(b contextcfg.Settings, priorView string, explicit map[string]bool) error {
	if explicit["notebook-view"] && b.View == "full" && priorView != "full" {
		return fmt.Errorf("the full notebook view is available in lmc-context-bench; choose catalog or tools")
	}
	if b.ExperimentalCompaction() {
		if !explicit["context-policy"] {
			return fmt.Errorf("saved session uses experimental context settings (policy %q, format %q); resume with -context-policy handoff or full, or use lmc-context-bench for the original settings", b.Policy, b.Format)
		}
		return fmt.Errorf("set -context-policy to full or handoff (experimental policies are available in lmc-context-bench)")
	}
	return nil
}
