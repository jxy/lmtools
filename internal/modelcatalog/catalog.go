package modelcatalog

import (
	"bytes"
	"encoding/json"
	"fmt"
	"lmtools/internal/constants"
	"sort"
	"strings"
	"time"
)

type Item struct {
	ID                         string
	Object                     string
	Created                    int64
	OwnedBy                    string
	DisplayName                string
	CreatedAt                  string
	MaxInputTokens             int64
	MaxOutputTokens            int64
	SupportedGenerationMethods []string
	Capabilities               map[string]interface{}
	Metadata                   map[string]interface{}
}

// The ALCF federated catalog combines OpenAI and Anthropic fields with
// vLLM's max_model_len. Other servers may use those extension names for
// different types. Read optional extensions only when their types fit.
type OpenAIModelsResponse struct {
	Object string            `json:"object"`
	Data   []OpenAIModelInfo `json:"data"`
	// The federated list also includes these Anthropic fields.
	HasMore any `json:"has_more"`
	FirstID any `json:"first_id"`
	LastID  any `json:"last_id"`
}

type OpenAIModelInfo struct {
	ID              string                 `json:"id"`
	Object          string                 `json:"object"`
	Created         int64                  `json:"created"`
	OwnedBy         string                 `json:"owned_by"`
	DisplayName     string                 `json:"display_name"`
	Capabilities    map[string]interface{} `json:"capabilities"`
	Type            any                    `json:"type"`
	CreatedAt       any                    `json:"created_at"`
	MaxTokens       any                    `json:"max_tokens"`
	MaxModelLen     any                    `json:"max_model_len"`
	MaxInputTokens  any                    `json:"max_input_tokens"`
	MaxOutputTokens any                    `json:"max_output_tokens"`
}

type ArgoModelsResponse struct {
	Object string          `json:"object"`
	Data   []ArgoModelInfo `json:"data"`
	Models []ArgoModelInfo `json:"models"`
}

type ArgoModelInfo struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	InternalID string `json:"internal_id"`
	Object     string `json:"object"`
	Created    int64  `json:"created"`
	OwnedBy    string `json:"owned_by"`
}

type GoogleModelsResponse struct {
	Models        []GoogleModelInfo `json:"models"`
	NextPageToken string            `json:"nextPageToken"`
}

type GoogleModelInfo struct {
	Name                       string   `json:"name"`
	BaseModelID                string   `json:"baseModelId"`
	Version                    string   `json:"version"`
	DisplayName                string   `json:"displayName"`
	Description                string   `json:"description"`
	InputTokenLimit            int64    `json:"inputTokenLimit"`
	OutputTokenLimit           int64    `json:"outputTokenLimit"`
	SupportedGenerationMethods []string `json:"supportedGenerationMethods"`
	Thinking                   *bool    `json:"thinking"`
	Temperature                *float64 `json:"temperature"`
	MaxTemperature             *float64 `json:"maxTemperature"`
	TopP                       *float64 `json:"topP"`
	TopK                       *int64   `json:"topK"`
}

type AnthropicModelsResponse struct {
	Models  []AnthropicModelInfo `json:"models"`
	Data    []AnthropicModelInfo `json:"data"`
	FirstID string               `json:"first_id"`
	HasMore bool                 `json:"has_more"`
	LastID  string               `json:"last_id"`
	// The federated list also includes OpenAI's object field.
	Object any `json:"object,omitempty"`
}

type AnthropicModelInfo struct {
	ID             string                 `json:"id"`
	DisplayName    string                 `json:"display_name"`
	CreatedAt      string                 `json:"created_at"`
	MaxInputTokens int64                  `json:"max_input_tokens"`
	MaxTokens      int64                  `json:"max_tokens"`
	Type           string                 `json:"type"`
	Capabilities   map[string]interface{} `json:"capabilities"`
	// Omit absent extensions when the fixture tool combines Anthropic pages.
	Object          any `json:"object,omitempty"`
	Created         any `json:"created,omitempty"`
	OwnedBy         any `json:"owned_by,omitempty"`
	MaxModelLen     any `json:"max_model_len,omitempty"`
	MaxOutputTokens any `json:"max_output_tokens,omitempty"`
}

type Projection struct {
	Models []ProjectionItem `json:"models"`
}

type ProjectionItem struct {
	ID          string `json:"id"`
	Object      string `json:"object"`
	OwnedBy     string `json:"owned_by"`
	DisplayName string `json:"display_name,omitempty"`
}

func Parse(provider string, data []byte) ([]Item, error) {
	switch constants.NormalizeProvider(provider) {
	case constants.ProviderArgo:
		return ParseArgo(data)
	case constants.ProviderOpenAI:
		return ParseOpenAI(data)
	case constants.ProviderGoogle:
		return ParseGoogle(data)
	case constants.ProviderAnthropic:
		return ParseAnthropic(data)
	default:
		return nil, fmt.Errorf("unsupported provider: %s", provider)
	}
}

func ParseArgo(data []byte) ([]Item, error) {
	created := time.Now().Unix()

	var models []string
	if err := json.Unmarshal(data, &models); err == nil {
		return buildItems(constants.ProviderArgo, created, models, nil), nil
	}

	var response struct {
		Models []string `json:"models"`
	}
	if err := json.Unmarshal(data, &response); err == nil && len(response.Models) > 0 {
		return buildItems(constants.ProviderArgo, created, response.Models, nil), nil
	}

	var objectResponse ArgoModelsResponse
	if err := json.Unmarshal(data, &objectResponse); err == nil {
		src := objectResponse.Data
		if len(src) == 0 {
			src = objectResponse.Models
		}
		if len(src) > 0 {
			items := make([]structuredModel, 0, len(src))
			for _, model := range src {
				items = append(items, structuredModel{
					ID:          firstNonEmpty(model.InternalID, model.ID),
					DisplayName: structuredDisplayName(model.ID, model.Name, model.InternalID),
					OwnedBy:     firstNonEmpty(model.OwnedBy, constants.ProviderArgo),
					Created:     model.Created,
				})
			}
			return buildStructuredItems(created, items), nil
		}
	}

	return nil, fmt.Errorf("unable to parse Argo models response")
}

// IsBareList reports whether a model list is a bare array, as the ALCF
// inference gateway's /resource_server/<cluster>/models is; such a list has
// no pages.
func IsBareList(data []byte) bool {
	trimmed := bytes.TrimSpace(data)
	return len(trimmed) > 0 && trimmed[0] == '['
}

func ParseOpenAI(data []byte) ([]Item, error) {
	var response OpenAIModelsResponse
	target := any(&response)
	if IsBareList(data) {
		target = &response.Data
	}
	if err := json.Unmarshal(data, target); err != nil {
		return nil, fmt.Errorf("parse OpenAI models: %w", err)
	}

	items := make([]Item, 0, len(response.Data))
	for _, model := range response.Data {
		// created_at is an RFC 3339 string in the federated list and Unix
		// seconds in Azure OpenAI's.
		created := model.Created
		if created == 0 {
			created = jsonInt(model.CreatedAt)
		}
		item := Item{
			ID:              model.ID,
			Object:          model.Object,
			Created:         created,
			CreatedAt:       jsonString(model.CreatedAt),
			OwnedBy:         model.OwnedBy,
			DisplayName:     model.DisplayName,
			MaxInputTokens:  jsonInt(model.MaxInputTokens),
			MaxOutputTokens: jsonInt(model.MaxTokens),
			Capabilities:    model.Capabilities,
		}
		items = append(items, item.withDefaults(constants.ProviderOpenAI, model.MaxModelLen, model.MaxOutputTokens))
	}
	return items, nil
}

// Prefer max_input_tokens and max_tokens when present. vLLM supplies the
// context as max_model_len and apiproxy names the output max_output_tokens.
func (item Item) withDefaults(owner string, maxModelLen, maxOutputTokens any) Item {
	item.Object = firstNonEmpty(item.Object, "model")
	item.OwnedBy = firstNonEmpty(item.OwnedBy, owner)
	if item.Created == 0 {
		item.Created = unixFromRFC3339(item.CreatedAt)
	}
	if item.MaxInputTokens == 0 {
		item.MaxInputTokens = jsonInt(maxModelLen)
	}
	if item.MaxOutputTokens == 0 {
		item.MaxOutputTokens = jsonInt(maxOutputTokens)
	}
	if len(item.Capabilities) == 0 {
		item.Capabilities = nil
	}
	return item
}

func ParseGoogle(data []byte) ([]Item, error) {
	items, _, err := ParseGooglePage(data)
	return items, err
}

// ParseGooglePage returns the models and the next pageToken, if any.
func ParseGooglePage(data []byte) ([]Item, string, error) {
	var response GoogleModelsResponse
	if err := json.Unmarshal(data, &response); err != nil {
		return nil, "", fmt.Errorf("parse Google models: %w", err)
	}

	items := make([]Item, 0, len(response.Models))
	for _, model := range response.Models {
		items = append(items, Item{
			ID:                         strings.TrimPrefix(model.Name, "models/"),
			Object:                     "model",
			OwnedBy:                    constants.ProviderGoogle,
			DisplayName:                model.DisplayName,
			MaxInputTokens:             model.InputTokenLimit,
			MaxOutputTokens:            model.OutputTokenLimit,
			SupportedGenerationMethods: append([]string(nil), model.SupportedGenerationMethods...),
			Metadata:                   googleModelMetadata(model),
		})
	}
	return items, response.NextPageToken, nil
}

func ParseAnthropic(data []byte) ([]Item, error) {
	items, _, err := ParseAnthropicPage(data)
	return items, err
}

// ParseAnthropicPage returns the models and the next after_id, if any.
// A bare array has no cursor.
func ParseAnthropicPage(data []byte) ([]Item, string, error) {
	var response AnthropicModelsResponse
	target := any(&response)
	if IsBareList(data) {
		target = &response.Data
	}
	if err := json.Unmarshal(data, target); err != nil {
		return nil, "", fmt.Errorf("parse Anthropic models: %w", err)
	}

	models := response.Models
	if len(models) == 0 {
		models = response.Data
	}
	if len(models) == 0 {
		return nil, "", fmt.Errorf("no models found in Anthropic response")
	}

	items := make([]Item, 0, len(models))
	for _, model := range models {
		item := Item{
			ID:              model.ID,
			Object:          firstNonEmpty(model.Type, jsonString(model.Object)),
			Created:         jsonInt(model.Created),
			CreatedAt:       model.CreatedAt,
			OwnedBy:         jsonString(model.OwnedBy),
			DisplayName:     model.DisplayName,
			MaxInputTokens:  model.MaxInputTokens,
			MaxOutputTokens: model.MaxTokens,
			Capabilities:    model.Capabilities,
		}
		items = append(items, item.withDefaults(constants.ProviderAnthropic, model.MaxModelLen, model.MaxOutputTokens))
	}
	if response.HasMore {
		return items, response.LastID, nil
	}
	return items, "", nil
}

func Sort(items []Item) {
	sort.Slice(items, func(i, j int) bool {
		return items[i].ID < items[j].ID
	})
}

func Project(items []Item) Projection {
	sorted := append([]Item(nil), items...)
	Sort(sorted)

	projected := make([]ProjectionItem, 0, len(sorted))
	for _, item := range sorted {
		object := item.Object
		if object == "" {
			object = "model"
		}
		projected = append(projected, ProjectionItem{
			ID:          item.ID,
			Object:      object,
			OwnedBy:     item.OwnedBy,
			DisplayName: item.DisplayName,
		})
	}

	return Projection{Models: projected}
}

func buildItems(owner string, created int64, ids []string, names map[string]string) []Item {
	items := make([]Item, 0, len(ids))
	for _, id := range ids {
		items = append(items, Item{
			ID:          id,
			Object:      "model",
			Created:     created,
			OwnedBy:     owner,
			DisplayName: names[id],
		})
	}
	return items
}

type structuredModel struct {
	ID          string
	DisplayName string
	OwnedBy     string
	Created     int64
}

func buildStructuredItems(created int64, models []structuredModel) []Item {
	items := make([]Item, 0, len(models))
	for _, model := range models {
		modelCreated := model.Created
		if modelCreated == 0 {
			modelCreated = created
		}
		items = append(items, Item{
			ID:          model.ID,
			Object:      "model",
			Created:     modelCreated,
			OwnedBy:     model.OwnedBy,
			DisplayName: model.DisplayName,
		})
	}
	return items
}

func structuredDisplayName(id, name, internalID string) string {
	switch {
	case name != "":
		return name
	case internalID != "" && id != internalID:
		return id
	default:
		return ""
	}
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

func unixFromRFC3339(value string) int64 {
	if value == "" {
		return 0
	}
	parsed, err := time.Parse(time.RFC3339, value)
	if err != nil {
		return 0
	}
	return parsed.Unix()
}

func googleModelMetadata(model GoogleModelInfo) map[string]interface{} {
	metadata := make(map[string]interface{})
	addStringMetadata(metadata, "base_model_id", model.BaseModelID)
	addStringMetadata(metadata, "version", model.Version)
	addStringMetadata(metadata, "description", model.Description)
	addFloatMetadata(metadata, "temperature", model.Temperature)
	addFloatMetadata(metadata, "max_temperature", model.MaxTemperature)
	addFloatMetadata(metadata, "top_p", model.TopP)
	if model.TopK != nil {
		metadata["top_k"] = *model.TopK
	}
	if model.Thinking != nil {
		metadata["thinking"] = *model.Thinking
	}
	if len(metadata) == 0 {
		return nil
	}
	return metadata
}

func addStringMetadata(metadata map[string]interface{}, key, value string) {
	if value != "" {
		metadata[key] = value
	}
}

func addFloatMetadata(metadata map[string]interface{}, key string, value *float64) {
	if value != nil {
		metadata[key] = *value
	}
}
