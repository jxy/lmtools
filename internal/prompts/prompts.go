// Package prompts centralizes built-in system prompts, tool instructions, and
// shared guidance text.
package prompts

import "lmtools/internal/constants"

// DefaultSystemPrompt is the standard system prompt when no tools are enabled
const DefaultSystemPrompt = "You are a brilliant assistant."

// ToolPromptOpening opens the built-in prompt of a run that advertises the
// universal_command tool.
const ToolPromptOpening = "You are a helpful assistant with access to the universal_command tool."

// ToolPromptRules are the rules for universal_command, which every system
// prompt of a run that advertises it is followed by. The device list is a
// shared constant so the prompt, schema, and executor cannot drift while
// this text remains immutable.
const ToolPromptRules = `Rules for universal_command:
- A separate [lmc] line after a batch reports host figures. The last [lmc] line of a command result gives its status.
- command is an argv array executed directly with execvpe-style semantics; no shell is implied.
- PATH resolves bare executable names. Shell features such as pipes, redirection, globbing, &&, and cd are not interpreted.
- A shell runs when called explicitly, for example ["sh","-c","grep -c ERROR *.log | sort -t: -k2 -n"].
- Use workdir to set the process working directory.
- Set at most one of stdin and stdin_file.
- Relative stdin_file, stdout_file, and stderr_file paths resolve against workdir when set. stdin_file must not be the same regular file as either output file.
- stdout_file and stderr_file replace captured output for those streams. If they name the same file, both streams share it.
- Streams without a redirection are combined and captured into the tool result. Redirection to a scratch file keeps that stream separately, or use /dev/null to throw it away. Long output shows the beginning and end. The marker names the capture file and how much it holds.
- Every redirection must name a regular file directly; symlinks and FIFOs are rejected. The only non-regular files accepted are ` +
	constants.PermittedCommandDevicesText + `.
- Two commands in the same round must not write to the same regular file; the round rejects both rather than interleaving them. The permitted devices are exempt, so any number of commands may use /dev/null at once.`

// ToolSystemPrompt is the built-in system prompt of a run that advertises
// the universal_command tool.
const ToolSystemPrompt = ToolPromptOpening + "\n\n" + ToolPromptRules

// ToolPromptOpeningWithoutCommand and ToolPromptGuidance replace the
// opening and the rules in a run that withholds universal_command through
// -tool-include or -tool-exclude: rules for a tool the model cannot call
// would only invite the call.
const (
	ToolPromptOpeningWithoutCommand = "You are a helpful assistant with access to tools."
	ToolPromptGuidance              = "Make only safe, relevant tool calls and use their results to complete the request."
)

// ToolSystemPromptWithoutCommand is the built-in system prompt of a run
// that withholds universal_command.
const ToolSystemPromptWithoutCommand = ToolPromptOpeningWithoutCommand + "\n\n" + ToolPromptGuidance

// Error messages
const (
	// ErrEmbedWithTool is shown when trying to use embed mode with tools
	ErrEmbedWithTool = "invalid flag combination: embed mode cannot be used with tool"

	// ErrEmbedWithSession is shown when trying to use embed mode with session flags
	ErrEmbedWithSession = "invalid flag combination: embed mode cannot be used with -resume"
)
