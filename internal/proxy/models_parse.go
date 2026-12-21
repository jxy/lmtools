package proxy

import (
	"context"
	"lmtools/internal/modelcatalog"
)

func parseArgoModels(ctx context.Context, data []byte) ([]modelcatalog.Item, string, error) {
	warnUnknownFields(ctx, data, modelcatalog.ArgoModelsResponse{}, "Argo models response")
	items, err := modelcatalog.ParseArgo(data)
	return items, "", err
}

func parseOpenAIModels(ctx context.Context, data []byte) ([]modelcatalog.Item, string, error) {
	warnUnknownFields(ctx, data, modelcatalog.OpenAIModelsResponse{}, "OpenAI models response")
	// Some catalogs include has_more and last_id, but those fields alone
	// don't specify which query parameter the server accepts.
	items, err := modelcatalog.ParseOpenAI(data)
	return items, "", err
}

func parseGoogleModels(ctx context.Context, data []byte) ([]modelcatalog.Item, string, error) {
	warnUnknownFields(ctx, data, modelcatalog.GoogleModelsResponse{}, "Google models response")
	return modelcatalog.ParseGooglePage(data)
}

func parseAnthropicModels(ctx context.Context, data []byte) ([]modelcatalog.Item, string, error) {
	warnUnknownFields(ctx, data, modelcatalog.AnthropicModelsResponse{}, "Anthropic models response")
	return modelcatalog.ParseAnthropicPage(data)
}
