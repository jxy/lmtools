package core

import (
	"lmtools/internal/providers"
	"slices"
	"strings"
)

func openAIRequestMap(payload PreparedRequestPayload) map[string]interface{} {
	reqMap := map[string]interface{}{
		"model":    payload.Model,
		"messages": marshalOpenAITypedMessages(payload.Messages, false),
		"stream":   payload.Stream,
	}
	if payload.Stream {
		reqMap["stream_options"] = map[string]interface{}{"include_usage": true}
	}
	addToolFields(reqMap, payload)
	addOpenAIOutputFields(reqMap, payload)
	return reqMap
}

func anthropicRequestMap(payload PreparedRequestPayload) map[string]interface{} {
	reqMap := map[string]interface{}{
		"model":    payload.Model,
		"messages": marshalAnthropicTypedMessages(payload.Messages, false),
		"stream":   payload.Stream,
	}
	if payload.System != "" {
		reqMap["system"] = payload.System
	}
	// The Anthropic Messages wire format (used by the direct anthropic provider
	// and the modern Argo claude* route) requires a positive max_tokens.
	reqMap["max_tokens"] = effectiveAnthropicMaxTokens(payload)
	addToolFields(reqMap, payload)
	addAnthropicOutputFields(reqMap, payload)
	applyPromptCache(reqMap, payload.PromptCache)
	return reqMap
}

// effectiveAnthropicMaxTokens resolves the max_tokens to send on an Anthropic-wire
// request: the explicit caller value when positive, otherwise the Claude
// compatibility default for the model.
func effectiveAnthropicMaxTokens(payload PreparedRequestPayload) int {
	if payload.MaxTokens > 0 {
		return payload.MaxTokens
	}
	return providers.DefaultClaudeMaxTokens(payload.Model)
}

func googleRequestMap(payload PreparedRequestPayload) map[string]interface{} {
	reqMap := map[string]interface{}{
		"contents": marshalGoogleTypedMessages(payload.Messages, false),
	}
	if payload.System != "" {
		reqMap["systemInstruction"] = googleSystemInstruction(payload.System)
	}
	if tools, ok := payload.Tools.([]GoogleTool); ok && len(tools) > 0 {
		reqMap["tools"] = tools
		reqMap["toolConfig"] = googleToolConfigMap(payload.ToolChoice)
	}
	addGoogleOutputFields(reqMap, payload)
	return reqMap
}

func applyOutputOptionsFromConfig(payload *PreparedRequestPayload, cfg RequestOptions) {
	if !cfg.ArgoLegacy && (cfg.ToolEnabled || cfg.Continuing) && cfg.PromptCache != "off" {
		payload.PromptCache = cfg.PromptCache
		if payload.PromptCache == "" {
			payload.PromptCache = "auto"
		}
	}
	payload.Effort = strings.ToLower(strings.TrimSpace(cfg.Effort))
	payload.ReasoningMode = strings.ToLower(strings.TrimSpace(cfg.ReasoningMode))
	payload.ReasoningContext = strings.ToLower(strings.TrimSpace(cfg.ReasoningContext))
	payload.MaxTokens = cfg.MaxTokens
	payload.JSONMode = cfg.JSONMode
	if schema := cfg.GetJSONSchema(); len(schema) > 0 {
		payload.JSONSchema = append(payload.JSONSchema[:0], schema...)
	}
}

func addOpenAIOutputFields(reqMap map[string]interface{}, payload PreparedRequestPayload) {
	if payload.MaxTokens > 0 {
		reqMap["max_completion_tokens"] = payload.MaxTokens
	}
	if effort := openAIReasoningEffort(payload.Effort); effort != "" {
		reqMap["reasoning_effort"] = effort
	}
	if responseFormat := openAIResponseFormat(payload); responseFormat != nil {
		reqMap["response_format"] = responseFormat
	}
}

func addAnthropicOutputFields(reqMap map[string]interface{}, payload PreparedRequestPayload) {
	outputConfig := make(map[string]interface{})
	if effort := anthropicOutputEffort(payload.Effort); effort != "" {
		outputConfig["effort"] = effort
		// Anthropic separates how much effort the model should use from whether
		// adaptive thinking is enabled. Request summarized display explicitly:
		// newer Claude models otherwise default to returning an empty thinking
		// field with only the encrypted signature.
		reqMap["thinking"] = map[string]interface{}{
			"type":    "adaptive",
			"display": "summarized",
		}
	}
	if format := anthropicOutputFormat(payload); format != nil {
		outputConfig["format"] = format
	}
	if len(outputConfig) > 0 {
		reqMap["output_config"] = outputConfig
	}
}

func addGoogleOutputFields(reqMap map[string]interface{}, payload PreparedRequestPayload) {
	generationConfig := make(map[string]interface{})
	if existing, ok := reqMap["generationConfig"].(map[string]interface{}); ok {
		generationConfig = existing
	}

	if payload.MaxTokens > 0 {
		generationConfig["maxOutputTokens"] = payload.MaxTokens
	}
	if payload.JSONMode || len(payload.JSONSchema) > 0 {
		generationConfig["responseMimeType"] = "application/json"
	}
	if len(payload.JSONSchema) > 0 {
		generationConfig["responseJsonSchema"] = payload.JSONSchema
	}
	if thinkingConfig := googleThinkingConfig(payload.Model, payload.Effort); thinkingConfig != nil {
		generationConfig["thinkingConfig"] = thinkingConfig
	}
	if len(generationConfig) > 0 {
		reqMap["generationConfig"] = generationConfig
	}
}

// EffortLevels are the reasoning effort values -effort and /effort accept.
var EffortLevels = []string{"none", "minimal", "low", "medium", "high", "xhigh", "max"}

// NormalizeEffort returns effort lowercased and trimmed when it names one of
// EffortLevels, and "" otherwise.
func NormalizeEffort(effort string) string {
	effort = strings.ToLower(strings.TrimSpace(effort))
	if slices.Contains(EffortLevels, effort) {
		return effort
	}
	return ""
}

func openAIReasoningEffort(effort string) string {
	return NormalizeEffort(effort)
}

func anthropicOutputEffort(effort string) string {
	switch strings.ToLower(strings.TrimSpace(effort)) {
	case "minimal", "low":
		return "low"
	case "medium", "high", "xhigh", "max":
		return strings.ToLower(strings.TrimSpace(effort))
	default:
		return ""
	}
}

func openAIResponseFormat(payload PreparedRequestPayload) map[string]interface{} {
	if len(payload.JSONSchema) > 0 {
		return map[string]interface{}{
			"type": "json_schema",
			"json_schema": map[string]interface{}{
				"name":   "response",
				"schema": payload.JSONSchema,
			},
		}
	}
	if payload.JSONMode {
		return map[string]interface{}{"type": "json_object"}
	}
	return nil
}

func anthropicOutputFormat(payload PreparedRequestPayload) map[string]interface{} {
	if len(payload.JSONSchema) > 0 {
		return map[string]interface{}{
			"type":   "json_schema",
			"schema": payload.JSONSchema,
		}
	}
	if payload.JSONMode {
		return map[string]interface{}{"type": "json_object"}
	}
	return nil
}

func googleThinkingConfig(model, effort string) map[string]interface{} {
	effort = strings.ToLower(strings.TrimSpace(effort))
	if effort == "" {
		return nil
	}

	modelLower := strings.ToLower(strings.TrimSpace(model))
	if strings.Contains(modelLower, "gemini-2.5") {
		budget, ok := googleThinkingBudget(effort)
		if !ok {
			return nil
		}
		return map[string]interface{}{"thinkingBudget": budget}
	}

	level := googleThinkingLevel(effort)
	if level == "" {
		return nil
	}
	return map[string]interface{}{"thinkingLevel": level}
}

func googleThinkingBudget(effort string) (int, bool) {
	switch effort {
	case "none":
		return 0, true
	case "minimal", "low":
		return 1024, true
	case "medium":
		return 8192, true
	case "high", "xhigh", "max":
		return 24576, true
	default:
		return 0, false
	}
}

func googleThinkingLevel(effort string) string {
	switch effort {
	case "minimal":
		return "minimal"
	case "low", "medium", "high":
		return effort
	case "xhigh", "max":
		return "high"
	default:
		return ""
	}
}

func googleSystemInstruction(system string) map[string]interface{} {
	return map[string]interface{}{
		"parts": []map[string]string{
			{"text": system},
		},
	}
}

func googleToolConfigMap(toolChoice interface{}) map[string]interface{} {
	config := map[string]interface{}{
		"mode": "AUTO",
	}
	choice, ok := toolChoice.(*ToolChoice)
	if !ok || choice == nil {
		return map[string]interface{}{"functionCallingConfig": config}
	}
	switch choice.Type {
	case "none":
		config["mode"] = "NONE"
	case "required":
		config["mode"] = "ANY"
	case "tool":
		config["mode"] = "ANY"
		if choice.Name != "" {
			config["allowedFunctionNames"] = []string{choice.Name}
		}
	}
	return map[string]interface{}{"functionCallingConfig": config}
}

func marshalOpenAITypedMessages(messages []TypedMessage, _ bool) []interface{} {
	return MarshalOpenAIMessagesForRequest(ToOpenAITyped(messages))
}

func marshalAnthropicTypedMessages(messages []TypedMessage, _ bool) []interface{} {
	return MarshalAnthropicMessagesForRequest(ToAnthropicTyped(messages))
}

func marshalGoogleTypedMessages(messages []TypedMessage, keepGoogleSystem bool) []interface{} {
	if keepGoogleSystem {
		return MarshalGoogleMessagesForRequest(ToGoogleForArgoTyped(messages))
	}
	return MarshalGoogleMessagesForRequest(ToGoogleTyped(messages))
}

func convertOpenAITools(tools []ToolDefinition, toolChoice *ToolChoice) ConvertedTools {
	openAITools := ConvertToolsToOpenAITyped(tools)
	return ConvertedTools{Tools: openAITools, ToolChoice: openAIToolChoiceForDefinitions(tools, toolChoice, false)}
}

// ConvertToolsForOpenAIChatCompatibility adapts native/custom tool definitions
// to ordinary OpenAI Chat function tools for compatibility backends.
func ConvertToolsForOpenAIChatCompatibility(tools []ToolDefinition, toolChoice *ToolChoice) ConvertedTools {
	openAITools := ConvertToolsToOpenAIChatCompatibleTyped(tools)
	if len(openAITools) == 0 {
		return ConvertedTools{}
	}
	return ConvertedTools{Tools: openAITools, ToolChoice: openAIToolChoiceForDefinitions(tools, toolChoice, true)}
}

func openAIToolChoiceForDefinitions(tools []ToolDefinition, toolChoice *ToolChoice, forceFunction bool) interface{} {
	if toolChoice == nil {
		return "auto"
	}
	if toolChoice.Type != "tool" || toolChoice.Name == "" {
		return toolChoice.Type
	}
	if !forceFunction && toolDefinitionType(tools, toolChoice.Name) == "custom" {
		return OpenAIToolChoice{
			Type: "custom",
			Custom: &OpenAIToolChoiceCustom{
				Name: toolChoice.Name,
			},
		}
	}
	return OpenAIToolChoice{
		Type: "function",
		Function: &OpenAIToolChoiceFunction{
			Name: toolChoice.Name,
		},
	}
}

func toolDefinitionType(tools []ToolDefinition, name string) string {
	for _, tool := range tools {
		if tool.Name == name {
			return tool.Type
		}
	}
	return ""
}

func convertAnthropicTools(tools []ToolDefinition, toolChoice *ToolChoice) ConvertedTools {
	anthropicTools := ConvertToolsToAnthropicTyped(tools)
	if len(anthropicTools) == 0 {
		return ConvertedTools{}
	}
	if toolChoice != nil {
		choiceType := toolChoice.Type
		if choiceType == "required" {
			choiceType = "any"
		}
		name := ""
		if choiceType == "tool" {
			if !anthropicToolExists(anthropicTools, toolChoice.Name) {
				return ConvertedTools{Tools: anthropicTools}
			}
			name = toolChoice.Name
		}
		return ConvertedTools{
			Tools: anthropicTools,
			ToolChoice: AnthropicToolChoice{
				Type: choiceType,
				Name: name,
			},
		}
	}
	return ConvertedTools{
		Tools: anthropicTools,
		ToolChoice: AnthropicToolChoice{
			Type: "auto",
		},
	}
}

func anthropicToolExists(tools []AnthropicTool, name string) bool {
	for _, tool := range tools {
		if tool.Name == name {
			return true
		}
	}
	return false
}

func convertGoogleTools(tools []ToolDefinition, toolChoice *ToolChoice) ConvertedTools {
	if toolChoice != nil {
		return ConvertedTools{
			Tools:      ConvertToolsToGoogleTyped(tools),
			ToolChoice: toolChoice,
		}
	}
	return ConvertedTools{
		Tools: ConvertToolsToGoogleTyped(tools),
	}
}
