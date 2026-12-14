package session

import (
	"lmtools/internal/core"
	"reflect"
)

func bindPrefix(h History, settings Settings, opts core.RequestOptions) {
	w := opts.Window
	if w == nil || w.Ready {
		return
	}
	var past *core.PromptPrefix
	var old Settings
	var head string
	for i := len(h.Messages) - 1; i >= 0; i-- {
		m := h.Messages[i]
		if head == "" {
			head = m.ID
		}
		if m.Prefix != nil {
			past = m.Prefix
			old = SettingsAt(h.Messages[:i+1])
			break
		}
	}
	fresh := opts
	fresh.Window = nil
	reset := !reflect.DeepEqual(old.System, settings.System) || old.Notebook != settings.Notebook || old.View != settings.View
	w.Bind(SystemPrompt(settings, fresh), opts, past, reset, head)
}
