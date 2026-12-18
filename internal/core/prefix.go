package core

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// PromptPrefix is the stable part of the request for one branch window.
// Tool routing and approval always come from the current process.
type PromptPrefix struct {
	CarryFacts  bool             `json:"carry_facts,omitempty"`
	FactsAfter  string           `json:"facts_after,omitempty"`
	System      string           `json:"system"`
	Tools       []ToolDefinition `json:"tools,omitempty"`
	OmitThrough string           `json:"omit_through,omitempty"`
	Boundary    string           `json:"boundary,omitempty"`
	Facts       string           `json:"facts,omitempty"`
}
type PromptWindow struct {
	Current, Fresh            PromptPrefix
	Ready, Changed, Recovered bool
	Head                      string
}

func (w *PromptWindow) Bind(system string, cfg RequestOptions, past *PromptPrefix, reset bool, head string) {
	cfg.Window = nil
	w.Head = head
	w.Fresh = PromptPrefix{System: system, Tools: AdvertisedTools(cfg), Facts: cfg.RunFacts}
	w.Current = w.Fresh
	w.Changed = true
	w.Ready = true
	// Switching back to full replay changes the prefix too. That path
	// can bypass the context engine entirely, so reset it here.
	full := !cfg.Context.Compacts() && cfg.Context.ManualCheckpoint == nil
	if past != nil && (!full || past.Boundary == "") {
		w.Current.Boundary = past.Boundary
		w.Current.CarryFacts = past.CarryFacts
		// Older runs could record tool instructions and approval facts
		// even when every server was skipped and both tool lists are empty.
		if !cfg.ToolEnabled && past.Facts != "" {
			reset = true
		}
		if !reset && compatibleTools(past.Tools, w.Fresh.Tools) {
			w.Current = *past
			w.Current.Tools = slices.Clone(past.Tools)
			for i := range w.Current.Tools {
				t := &w.Current.Tools[i]
				t.MCPServer = w.Fresh.Tools[i].MCPServer
				t.MCPTool = w.Fresh.Tools[i].MCPTool
			}
			w.Changed = past.Facts != cfg.RunFacts
			if w.Changed {
				w.Current.FactsAfter = ""
			}
			w.Current.Facts = cfg.RunFacts
			return
		}
	}
	w.Current.OmitThrough = head
}

func compatibleTools(a, b []ToolDefinition) bool {
	if len(a) != len(b) {
		return false
	}
	for i, t := range a {
		if t.Name != b[i].Name || t.Type != b[i].Type {
			return false
		}
		if b[i].MCPServer != "" {
			old, _ := json.Marshal(t.InputSchema)
			now, _ := json.Marshal(b[i].InputSchema)
			if !bytes.Equal(old, now) {
				return false
			}
		}
	}
	return true
}

func (w *PromptWindow) Cut(boundary string) {
	if w == nil || !w.Ready || boundary == w.Current.Boundary {
		return
	}
	after := w.Current.FactsAfter
	w.Current = w.Fresh
	w.Current.FactsAfter = after
	w.Current.CarryFacts = boundary != ""
	w.Current.Boundary = boundary
	w.Current.OmitThrough = w.Head
	w.Changed = true
}

func (w *PromptWindow) Snapshot() *PromptPrefix {
	if w == nil || !w.Changed {
		return nil
	}
	copy := w.Current
	return &copy
}

func RunFacts(cfg RequestOptions, canPrompt bool) string {
	if !cfg.ToolEnabled {
		return ""
	}
	policy := approvalPolicy{whitelistConfigured: cfg.ToolWhitelist != "", autoApprove: cfg.ToolAutoApprove, canPrompt: canPrompt && !cfg.ToolNonInteractive}
	facts := fmt.Sprintf("[lmc] round limit %d | %s", cfg.GetMaxToolRounds(), policy.description(cfg.ToolBlacklist != ""))
	if !cfg.ExcludesTool(UniversalCommandToolName) {
		facts += fmt.Sprintf(" | command timeout %s", cfg.GetToolTimeout())
	}
	return facts
}

func WithRunFacts(blocks []Block, facts string) []Block {
	if facts != "" {
		blocks = append(blocks, TextBlock{Text: facts, Host: "run"})
	}
	return blocks
}

// FilterThinking leaves the stored transcript intact.
func FilterThinking(blocks []Block) []Block {
	return slices.DeleteFunc(slices.Clone(blocks), func(b Block) bool {
		r, ok := b.(ReasoningBlock)
		return ok && strings.EqualFold(r.Provider, "anthropic")
	})
}
