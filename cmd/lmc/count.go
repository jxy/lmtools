package main

import (
	"context"
	"lmtools/internal/core"
	"lmtools/internal/workingcontext"
)

func (env *turnEnv) contextSender(_ *workingcontext.Engine, pending *core.Maintenance) contextSender {
	return func(ctx context.Context, cfg core.RequestOptions, messages []core.TypedMessage, tools []core.ToolDefinition, op string) (core.Response, error) {
		req, body, err := core.BuildChatRequest(cfg, messages, core.ChatBuildOptions{ToolDefs: tools})
		if err != nil {
			return core.Response{}, err
		}
		return env.generateContext(ctx, cfg, req, body, op, pending)
	}
}
