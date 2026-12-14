package core

import (
	"context"
	"encoding/json"
	"lmtools/internal/contextcfg"
	"lmtools/internal/prompts"
	"net/http"
	"os"
	"time"
)

// Role represents a message role in a conversation
type Role string

const (
	RoleSystem    Role = "system"
	RoleDeveloper Role = "developer"
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
	RoleTool      Role = "tool"
)

// RequestOptions is the concrete request configuration consumed by core and
// session code after CLI flag parsing has applied defaults and validation.
type RequestOptions struct {
	PromptCache           string
	Continuing            bool
	ToolShownBytes        int
	Captures              *TempCaptures
	Window                *PromptWindow
	RunFacts              string
	Context               contextcfg.Binding
	User                  string
	Model                 string
	System                string
	EffectiveSystem       string
	SystemExplicitlySet   bool
	Developer             string // pending instruction for the first new user turn
	Env                   string
	ArgoLegacy            bool
	Embed                 bool
	StreamChat            bool
	Provider              string
	ProviderURL           string
	APIKeyFile            string
	Effort                string
	ReasoningMode         string
	ReasoningContext      string
	MaxTokens             int
	JSONMode              bool
	JSONSchema            json.RawMessage
	OpenAIResponses       bool
	AnthropicBearer       bool
	ToolEnabled           bool
	ImplicitNotebookTools bool // The notebook alone supplied the run's tool selection.
	ToolTimeout           time.Duration
	ToolWhitelist         string
	ToolBlacklist         string
	ToolAutoApprove       bool
	ToolNonInteractive    bool
	MaxToolRounds         int
	MaxToolParallel       int
	ToolMaxOutputBytes    int
	// Images are the -image attachments for this run's user turn, already
	// loaded as data URLs. They join the stdin prompt through
	// UserMessageBlocks.
	Images []ImageBlock
	// MCP is the connected MCP servers, nil when none are configured. Their
	// tools are advertised after the built-in ones and the executor routes
	// calls to them through it.
	MCP MCPTools
	// ExcludedTools are the built-in tools the run withholds: named by
	// -tool-exclude, or left out of -tool-include. They are not advertised,
	// the executor refuses a call to one, and the built-in tool prompt does
	// without the command rules when universal_command is among them.
	ExcludedTools []string
}

// ExcludesTool reports whether a built-in tool is withheld from the run.
func (o RequestOptions) ExcludesTool(name string) bool {
	for _, excluded := range o.ExcludedTools {
		if excluded == name {
			return true
		}
	}
	return false
}

func (o RequestOptions) GetEffectiveSystem() string {
	if o.EffectiveSystem != "" {
		return o.EffectiveSystem
	}
	if o.SystemExplicitlySet {
		return o.System
	}
	if o.System == "" {
		return prompts.DefaultSystemPrompt
	}
	return o.System
}

func (o RequestOptions) GetJSONSchema() json.RawMessage {
	return append(json.RawMessage(nil), o.JSONSchema...)
}

func (o RequestOptions) GetToolTimeout() time.Duration {
	if o.ToolTimeout <= 0 {
		return DefaultToolTimeout
	}
	return o.ToolTimeout
}

func (o RequestOptions) GetMaxToolRounds() int {
	if o.MaxToolRounds <= 0 {
		return DefaultMaxToolRounds
	}
	return o.MaxToolRounds
}

func (o RequestOptions) GetMaxToolParallel() int {
	if o.MaxToolParallel <= 0 {
		return DefaultMaxToolParallel
	}
	return o.MaxToolParallel
}

func (o RequestOptions) GetToolMaxOutputBytes() int {
	if o.ToolMaxOutputBytes <= 0 {
		return int(DefaultMaxOutputSize)
	}
	if o.ToolMaxOutputBytes > MaxToolOutputBytes {
		return MaxToolOutputBytes
	}
	return o.ToolMaxOutputBytes
}

// Logger interface for logging operations
type Logger interface {
	GetLogDir() string
	LogJSON(logDir, prefix string, data []byte) error
	CreateLogFile(logDir, prefix string) (*os.File, string, error)
	Debugf(format string, args ...interface{})
	IsDebugEnabled() bool
}

// SessionStore provides an abstraction for session storage operations
// This interface replaces the multiple callback functions in ToolExecutionConfig
type SessionStore interface {
	// SaveAssistant saves an assistant message with optional tool calls
	SaveAssistant(ctx context.Context, text string, calls []ToolCall, model string) (path, messageID string, err error)

	// SaveToolResults saves tool execution results with optional additional text
	SaveToolResults(ctx context.Context, results []ToolResult, additionalText string) (path, messageID string, err error)

	// GetPath returns the current session path
	GetPath() string
}

// AssistantThoughtSignatureStore optionally extends SessionStore with provider-
// specific assistant metadata persistence.
type AssistantThoughtSignatureStore interface {
	SaveAssistantWithThoughtSignature(ctx context.Context, text string, calls []ToolCall, model string, thoughtSignature string) (path, messageID string, err error)
}

type AssistantResponseStore interface {
	SaveAssistantResponse(ctx context.Context, response Response, model string) (path, messageID string, err error)
}

// RequestBuild encapsulates the result of building an HTTP request
// This struct replaces the multiple return values from buildHTTPRequest
type RequestBuild struct {
	Request  *http.Request    // The HTTP request
	Body     []byte           // The request body (for logging)
	Model    string           // The model to use
	ToolDefs []ToolDefinition // Tool definitions (if any)
}

// Notifier interface for user notifications
// This interface decouples core from CLI-specific output concerns
type Notifier interface {
	Infof(format string, args ...interface{})
	Warnf(format string, args ...interface{})
	Errorf(format string, args ...interface{})
	Promptf(format string, args ...interface{})
}

// Approver resolves interactive tool decisions. The executor owns command
// validation, policy, display ordering, and execution.
type Approver interface {
	Approve(ctx context.Context, args UniversalCommandArgs) (Approval, error)
	// ApproveImage asks whether the file a view_image call loaded may be sent
	// to the provider. image is the block as read and sniffed, so the question
	// names the type and size of what will actually be sent rather than what
	// the path suggested.
	ApproveImage(ctx context.Context, args ViewImageArgs, image ImageBlock) (Approval, error)
	// ApproveMCP asks whether an MCP tool may be called with the arguments
	// the model gave, which the review line above the prompt has shown.
	ApproveMCP(ctx context.Context, call MCPCall) (Approval, error)
	// ApproveToolRoundLimitReset grants another block of maxRounds tool-call rounds.
	ApproveToolRoundLimitReset(ctx context.Context, maxRounds int) (bool, error)
	// ApproveRerun asks whether to run again a call an earlier run started
	// without recording its outcome. Policy cannot answer this question: a
	// whitelist or -tool-auto-approve says the command may run, not that
	// running it twice is safe, so only a person can say yes.
	ApproveRerun(ctx context.Context, call ToolCall) (Approval, error)
}
