package main

import (
	"context"
	"fmt"
	"io"
	"lmtools/internal/core"
	"lmtools/internal/errors"
	"lmtools/internal/ui"
	"lmtools/internal/ui/tools"
	"os"
	"strings"
)

// cliApprover implements the core.Approver interface for CLI interaction
type cliApprover struct {
	notifier core.Notifier
	answers  answerSource
	history  *replHistory
	stop     context.CancelCauseFunc
	// quietCancel leaves an interrupted question unannounced: the REPL
	// reports the cancelled turn once, in words of its own.
	quietCancel bool
	// bell, when set, is the REPL's /bell setting: on, the terminal rings
	// as a question appears.
	bell *bool
	// columns, when set, is the terminal's width, within which a question
	// above the editor's answer line wraps like the tool transcript.
	columns func() int
	// showOutput, when set, prints an output the transcript shortened, for
	// /show output at a question; the REPL sets it.
	showOutput func(ctx context.Context, argument string)
}

// newOperatorToolSurface builds the operator-facing half of tool execution:
// the notifier the command review renders through, and the approver that reads
// the answer. Both halves share one stream, because approving a command the
// operator was never shown defeats the review — whichever stream can carry the
// question must also carry the command it asks about.
//
// The approver is nil when this process cannot hold an approval conversation,
// which is what makes the executor deny by default instead of prompting into
// the void; the review then stays on the ordinary notifier.
//
// A conversation needs both halves. Reading the answer needs a terminal on
// stdin and there is no substitute, since lmc's own prompt arrives there when
// it is piped; input, which owns stdin, reads the answers. Showing the
// question normally uses stderr, but `lmc -tool 2>lmc.log` is a documented
// invocation and redirecting a log should not silently turn approval off, so
// a redirected stderr falls back to the controlling terminal. The descriptor
// lives as long as the process.
func newOperatorToolSurface(notifier core.Notifier, input *inputOwner) (core.Notifier, core.Approver) {
	if !input.terminal {
		return notifier, nil
	}
	promptNotifier := approvalPromptNotifier(notifier)
	if promptNotifier == nil {
		return notifier, nil
	}
	return promptNotifier, newApprover(promptNotifier, input)
}

// newApprover asks its questions on notifier and reads the answers through
// input.
func newApprover(notifier core.Notifier, input *inputOwner) *cliApprover {
	return &cliApprover{notifier: notifier, answers: input.answers()}
}

// approvalPromptNotifier picks where the question is asked. It returns nil only
// when there is nowhere the operator would see it.
func approvalPromptNotifier(notifier core.Notifier) core.Notifier {
	if isTerminalFile(os.Stderr) {
		return notifier
	}
	tty, err := os.OpenFile("/dev/tty", os.O_WRONLY, 0)
	if err != nil {
		return nil
	}
	return ui.NewNotifierWithWriter(tty)
}

// newCLIApproverWithReader reads answers from input as a stream.
func newCLIApproverWithReader(notifier core.Notifier, input io.Reader) *cliApprover {
	return &cliApprover{notifier: notifier, answers: newStreamAnswers(input)}
}

// question is what an approval question says: the prompt, and the notices
// for an answer missing because input ended, a question cancelled, and
// input typed before the question that was discarded. remaining counts the
// later calls an answer of "a" approves along with this one; zero means the
// answer is not offered. enterApproves makes an empty answer the same as
// "a"; otherwise it denies. Input that ends without an answer denies either
// way.
type question struct {
	prompt, eofNotice, cancelNotice, discardedNotice string
	compose, enterApproves                           bool
	remaining                                        int
	// lead opens the question, before any notice: a named question
	// starts after an empty line, apart from the calls listed above it.
	lead string
}

// toolQuestion asks about one call. The executor shows a round's calls before
// it asks about any of them, and says which call each question is about; such
// a question starts the line with the call's number. A question asked without
// a round, such as a rerun, sits under the call's review block, aligned with
// its detail column. enterApproves makes Enter approve the call, and the rest
// of the round where later calls would ask.
func toolQuestion(ctx context.Context, ask, eofNotice, cancelNotice string, enterApproves bool) question {
	q := question{
		compose:         true,
		enterApproves:   enterApproves,
		eofNotice:       "\n" + tools.DetailIndent + eofNotice + "\n",
		cancelNotice:    "\n" + tools.DetailIndent + cancelNotice + "\n",
		discardedNotice: tools.DetailIndent + discardedInputNotice + "\n",
	}
	target, inRound := core.ApprovalTargetFrom(ctx)
	if inRound {
		q.remaining = target.Remaining
	}
	choices := toolApprovalChoices
	switch {
	case enterApproves && q.remaining > 0:
		choices = toolApprovalChoicesAll
	case enterApproves:
		choices = toolApprovalChoicesYes
	case q.remaining > 0:
		choices = toolApprovalChoicesWithRest
	}
	q.prompt = tools.DetailIndent + ask + choices
	if inRound {
		q.prompt = fmt.Sprintf("[%d/%d] %s%s", target.Index+1, target.Total, ask, choices)
		q.lead = "\n"
	}
	return q
}

// commandName names a command inside a question by its program.
func commandName(args core.UniversalCommandArgs) string {
	call := core.ToolCall{Name: core.UniversalCommandToolName}
	name := core.ToolCallDisplayName(call, &args)
	if args.Background {
		name += " in the background"
	}
	return name
}

// discardedInputNotice reports a complete line that was typed before a
// question appeared and dropped, so it could not answer the question.
const discardedInputNotice = "Discarded input typed before this question."

// The capital letter is what Enter answers. A command, image, or MCP call
// takes Y, or A where later calls in the round would ask; a rerun takes N.
const (
	toolApprovalChoicesYes      = "[Y/n or reason; /ed to edit]: "
	toolApprovalChoicesAll      = "[y/n/A = this and the rest, or reason; /ed to edit]: "
	toolApprovalChoices         = "[y/N or reason; /ed to edit]: "
	toolApprovalChoicesWithRest = "[y/N, a = this and the rest, or reason; /ed to edit]: "
)

func (a *cliApprover) Approve(ctx context.Context, args core.UniversalCommandArgs) (core.Approval, error) {
	// The tool UI renders the command through this same notifier immediately
	// above this prompt — newOperatorToolSurface hands both halves one stream —
	// so the question and its outcomes line up under that block's detail column.
	return a.ask(ctx, toolQuestion(ctx,
		"Allow "+commandName(args)+"? ",
		"No interactive input available; denying by default.",
		"Approval prompt cancelled.",
		true,
	))
}

// ApproveImage asks about the file a view_image call read. The review line
// above it showed the path the model asked for; the question names the type
// and size of what was actually read, which is what will be sent.
func (a *cliApprover) ApproveImage(ctx context.Context, _ core.ViewImageArgs, image core.ImageBlock) (core.Approval, error) {
	send := fmt.Sprintf("Send %s to the model? ", core.DescribeImageBlock(image))
	return a.ask(ctx, toolQuestion(ctx, send,
		"No interactive input available; denying by default.",
		"Approval prompt cancelled.",
		true,
	))
}

// ApproveMCP asks about a call to an MCP tool. The review line above it
// showed the server, the tool, and the arguments; the question names the
// server and tool the way a rule would.
func (a *cliApprover) ApproveMCP(ctx context.Context, call core.MCPCall) (core.Approval, error) {
	ask := "Call " + core.DisplayName(call.Server+"/"+call.Tool) + "? "
	return a.ask(ctx, toolQuestion(ctx, ask,
		"No interactive input available; denying by default.",
		"Approval prompt cancelled.",
		true,
	))
}

// ApproveRerun asks about a call an earlier run started without recording
// its outcome. The notice above it named the call and its arguments; running
// it again may repeat whatever it already did, which is why the answer
// defaults to no and no policy can give it.
func (a *cliApprover) ApproveRerun(ctx context.Context, call core.ToolCall) (core.Approval, error) {
	ask := "Run " + core.ToolCallDisplayName(call, nil) + " again? It may already have run. "
	return a.ask(ctx, toolQuestion(ctx, ask,
		"No interactive input available; not running it again.",
		"Rerun prompt cancelled.",
		false,
	))
}

func (a *cliApprover) ApproveToolRoundLimitReset(ctx context.Context, maxRounds int) (bool, error) {
	approval, err := a.ask(ctx, question{
		prompt:          fmt.Sprintf("\nTool-call round limit reached (%d). Reset it and continue? [y/N]: ", maxRounds),
		eofNotice:       "\nNo interactive input available; keeping the tool-call round limit.\n",
		cancelNotice:    "\nTool-call round prompt cancelled.\n",
		discardedNotice: "\n" + discardedInputNotice,
	})
	return approval.Approved, err
}

// ask holds the approval conversation every question shares: refuse a
// question that is already cancelled, show it, and read the answer. The
// answer source shows the question once it has dropped what was typed
// before, and says whether that held a complete line, which the notice
// reports above the question.
func (a *cliApprover) ask(ctx context.Context, q question) (core.Approval, error) {
	if err := ctx.Err(); err != nil {
		return core.Approval{}, err
	}
	bound := maxAnswerBytes
	readBound := bound
	if q.compose {
		bound = maxTurnBytes
		readBound = bound + 2 // Continuation marker and carriage return.
	}
	editing := false
	// question is the question alone, for asking again after a command.
	question := tools.Wrap(strings.TrimRight(q.prompt, " "), a.columns)
	if owner, ok := a.answers.(*inputOwner); ok && owner.editing {
		editing = true
		// The question keeps its indent; only the space that would have
		// held the answer goes, since the answer has a line of its own.
		q.prompt = question + "\n" + approvalPrompt
		owner.setPrompt(approvalPrompt)
	}
	rang := false
	show := func(discardedLine bool) {
		if q.lead != "" {
			a.notifier.Promptf("%s", q.lead)
		}
		if discardedLine {
			a.notifier.Promptf("%s", q.discardedNotice)
		}
		if a.bell != nil && *a.bell && !rang {
			rang = true
			a.notifier.Promptf("\a")
		}
		a.notifier.Promptf("%s", q.prompt)
	}
	reask := func() {
		a.notifier.Promptf("\n%s\n", strings.TrimLeft(question, "\n"))
	}
	var got inputLine
	var err error
	for {
		got, err = a.answers.answer(ctx, readBound, show)
		if err == nil && q.compose && !got.eof {
			got, err = a.composeAnswer(ctx, got, reask, q)
		}
		// A question that composes its answer runs commands as they come;
		// a plain one runs a command here and asks again. A command is
		// never an answer, and pasted text is never a command.
		if err != nil || got.eof || q.compose || got.keptStart || !isREPLCommand(strings.TrimSpace(got.text)) {
			break
		}
		a.questionCommand(ctx, strings.TrimSpace(got.text), q)
	}
	if err == nil {
		err = ctx.Err()
	}
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			if !a.quietCancel {
				a.notifier.Promptf("%s", q.cancelNotice)
			}
			return core.Approval{}, ctxErr
		}
		return core.Approval{}, errors.WrapError("read response", err)
	}
	if got.eof && editing {
		// In the editor Ctrl-D ends input only on an empty line, and an
		// answer nobody gave is a refusal. Only Enter submits; text an
		// unfinished paste left behind is discarded.
		if got.text != "" || got.tooLong {
			a.notifier.Infof("Unsubmitted approval draft discarded.")
		}
		a.notifier.Promptf("\n%sDenied.\n", tools.DetailIndent)
		return core.Approval{}, nil
	}
	if got.eof {
		if q.compose {
			text, continues := continuationMarker(strings.TrimSuffix(got.text, "\r"))
			// A command cannot run once input has ended, and is never an
			// answer.
			if continues || isREPLCommand(text) {
				a.notifier.Infof("Unsubmitted approval draft discarded.")
				got.text = ""
			} else {
				got.text = text
				if strings.HasPrefix(text, "//") {
					got.text = text[1:]
				}
			}
		}
		// An answer and the end of input arrive together when the operator
		// types y and then Ctrl-D; reading only the end would turn their
		// approval into a denial. Input that ends with no answer denies,
		// whatever Enter would have answered: only a submitted empty answer
		// is Enter, and blanks with no Enter after them are no answer.
		if strings.TrimSpace(got.text) == "" && !got.tooLong {
			a.notifier.Promptf("%s", q.eofNotice)
			return core.Approval{}, nil
		}
		// Nothing terminated the answer, so nothing terminated the echo of
		// it either; close the prompt line the way a typed newline would.
		a.notifier.Promptf("\n")
	}
	if got.tooLong || len(got.text) > bound {
		a.notifier.Warnf("Approval response is too long; denying without a reason.")
		return core.Approval{}, nil
	}
	approval := parseApprovalAnswer(got.text, q.enterApproves)
	switch {
	case approval.Rest && q.remaining > 0:
		a.notifier.Promptf("%sApproved this call and the remaining %s.\n", tools.DetailIndent, core.Plural(q.remaining, "call"))
	case approval.Approved && strings.TrimSpace(got.text) == "":
		// Enter leaves the answer line empty; say what it answered.
		a.notifier.Promptf("%sApproved.\n", tools.DetailIndent)
	}
	return approval, nil
}

// parseApprovalAnswer classifies a submitted answer. y or yes approves; a or
// all approves the rest of the round too, which is this call alone when no
// later call would ask; n or no denies; anything else denies with the text
// as the reason. An empty answer counts as a when enterApproves, and as n
// otherwise.
func parseApprovalAnswer(line string, enterApproves bool) core.Approval {
	text := strings.TrimSpace(line)
	switch {
	case isAffirmativeAnswer(text):
		return core.Approval{Approved: true}
	case strings.EqualFold(text, "a") || strings.EqualFold(text, "all") || (text == "" && enterApproves):
		return core.Approval{Approved: true, Rest: true}
	case text == "" || strings.EqualFold(text, "n") || strings.EqualFold(text, "no"):
		return core.Approval{}
	}
	return core.Approval{Reason: text}
}

// Only a complete y or yes approves; every other reply denies permission.
func isAffirmativeAnswer(line string) bool {
	switch strings.TrimSpace(strings.ToLower(line)) {
	case "y", "yes":
		return true
	default:
		return false
	}
}

// questionCommand runs a command typed at a question: /show output prints an
// output the transcript shortened, and /help explains the answers. Anything
// else gets a note, so a command never becomes an answer.
func (a *cliApprover) questionCommand(ctx context.Context, text string, q question) {
	command, argument := splitREPLCommand(text)
	field, rest, _ := strings.Cut(argument, " ")
	switch {
	case command == "/show" && field == "output" && a.showOutput != nil:
		a.showOutput(ctx, strings.TrimSpace(rest))
	case command == "/help":
		a.notifier.Promptf("%s", tools.Wrap(a.questionGuide(q), a.columns))
	default:
		a.notifier.Promptf("%s\n", tools.Wrap(a.questionCommandsNote(q.compose), a.columns))
	}
}

// questionCommandsNote names the commands a question understands.
func (a *cliApprover) questionCommandsNote(compose bool) string {
	var commands []string
	if a.showOutput != nil {
		commands = append(commands, "/show output [N]")
	}
	commands = append(commands, "/help")
	if !compose {
		verb := " work."
		if len(commands) == 1 {
			verb = " works."
		}
		return tools.DetailIndent + "At this question, " + listed(commands) + verb
	}
	commands = append(commands, "/ed")
	return tools.DetailIndent + "At a question, " + listed(commands) + " work.\n" +
		tools.DetailIndent + "To give a reason that starts with /, begin it with //."
}

// listed joins items as a sentence lists them: a, a and b, or a, b, and c.
func listed(items []string) string {
	switch len(items) {
	case 0:
		return ""
	case 1:
		return items[0]
	case 2:
		return items[0] + " and " + items[1]
	}
	return strings.Join(items[:len(items)-1], ", ") + ", and " + items[len(items)-1]
}

// questionGuide explains the answers a question takes and the commands it
// understands.
func (a *cliApprover) questionGuide(q question) string {
	indent := tools.DetailIndent
	var b strings.Builder
	switch {
	case q.compose && q.enterApproves:
		b.WriteString(indent + "Enter, a, or all approves this call and the rest of the round;\n")
		b.WriteString(indent + "y or yes approves this call alone.\n")
		b.WriteString(indent + "n or no denies it; other text denies it and is your reason.\n")
		b.WriteString(indent + "/ed edits the answer; to give a reason that starts with /, begin it with //.\n")
	case q.compose:
		b.WriteString(indent + "y or yes approves this call; a or all approves it and the rest of the round.\n")
		b.WriteString(indent + "n, no, or Enter denies it; other text denies it and is your reason.\n")
		b.WriteString(indent + "/ed edits the answer; to give a reason that starts with /, begin it with //.\n")
	default:
		b.WriteString(indent + "y or yes continues; n, no, Enter, or other text stops here.\n")
	}
	if a.showOutput != nil {
		b.WriteString(indent + "/show output [N] prints an output the transcript shortened.\n")
	}
	b.WriteString(indent + "Ctrl-C cancels the turn.\n")
	return b.String()
}
