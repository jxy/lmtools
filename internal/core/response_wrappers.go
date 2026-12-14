package core

func parseOpenAIResponse(data []byte, isEmbed bool) (Response, error) {
	return parseOpenAIResponseDetailed(data, isEmbed)
}

func parseArgoResponse(data []byte, isEmbed bool) (Response, error) {
	text, toolCalls, err := parseArgoResponseWithTools(data, isEmbed)
	return Response{Text: text, ToolCalls: toolCalls, Blocks: responseBlocksFromParts(text, toolCalls, "")}, err
}
