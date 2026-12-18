package core

import "fmt"

// RoundInfo is host feedback. Keep the numbers beside the rendered
// block so a handoff can update the estimate without parsing prose.
type RoundInfo struct {
	Number, Limit, Context, Window, Ceiling int
	Jobs                                    string `json:"jobs,omitempty"`
}

func (r RoundInfo) Block() TextBlock {
	s := fmt.Sprintf("[lmc] round %d/%d | context ~%d", r.Number, r.Limit, r.Context)
	if r.Window > 0 {
		s += fmt.Sprintf("/%d", r.Window)
	}
	if r.Ceiling > 0 {
		s += fmt.Sprintf(" | handoff at %d", r.Ceiling)
	}
	if r.Jobs != "" {
		s += " | " + r.Jobs
	}
	return TextBlock{Host: "round", Text: s, Round: &r}
}

// ToolResultsMessageBlocks builds the canonical block layout of the user
// message that carries one round of tool results: a tool_result block per
// result, in order, then a single text block when additionalText (truncation
// notes) is non-empty. Every builder of that message must go through here so
// staged requests, in-memory history, and persisted sessions agree.
// toolNamesByID may be nil when names are resolved later from the preceding
// assistant tool_use blocks.
func ToolResultsMessageBlocks(results []ToolResult, additionalText string, toolNamesByID map[string]string) []Block {
	blocks := make([]Block, 0, len(results)+1)
	for _, result := range results {
		blocks = append(blocks, ToolResultBlockFromResult(result, toolNamesByID[result.ID]))
	}
	if additionalText != "" {
		blocks = append(blocks, TextBlock{Text: additionalText})
	}
	if len(results) > 0 {
		if info := results[len(results)-1].Round; info != nil {
			blocks = append(blocks, info.Block())
		}
	}
	return blocks
}

// ToolResultBlockFromResult converts an execution result into a message block.
// Failed commands keep captured output so the model can diagnose and recover.
// Images come along unchanged: this is the one place a result becomes a
// block, so it is the one place an image loaded by view_image joins the
// message the provider is sent and the session records.
func ToolResultBlockFromResult(result ToolResult, name string) ToolResultBlock {
	block := ToolResultBlock{
		ToolUseID: result.ID, Handoff: result.Handoff,
		Name:    name,
		Content: result.ShownOutput(),
		Images:  append([]ImageBlock(nil), result.Images...),
	}
	if result.Error != "" {
		block.IsError = true
		block.Content = formatFailedToolResultContent(result)
	}
	if result.CommandStatus != "" && !result.NotRun {
		if block.Content != "" && block.Content[len(block.Content)-1] != '\n' {
			block.Content += "\n"
		}
		block.Content += result.CommandStatus
	}
	return block
}

// notRunStatement is added here so every pre-execution failure tells the model
// that no command ran without duplicating that wording at each failure site.
const notRunStatement = "Command was not executed."

func formatFailedToolResultContent(result ToolResult) string {
	message := result.Error
	if result.NotRun {
		message = notRunStatement + "\n" + message
	}
	if result.Output == "" && result.Capture == nil {
		return message
	}
	return fmt.Sprintf("Output:\n%s\n\nError:\n%s", result.ShownOutput(), message)
}
