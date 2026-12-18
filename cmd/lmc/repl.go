package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"lmtools/internal/config"
	"lmtools/internal/constants"
	"lmtools/internal/core"
	"lmtools/internal/logger"
	"lmtools/internal/session"
	"lmtools/internal/ui"
	"lmtools/internal/ui/tools"
	"os"
	"os/signal"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
)

// The prompts a loop shows when standard input is a terminal: one for a
// fresh turn, one for a line that continues it.
const (
	freshPrompt        = "you> "
	continuationPrompt = "...> "
	// An approval answer sits at the detail column, under its question.
	approvalPrompt             = tools.DetailIndent + "> "
	approvalContinuationPrompt = tools.DetailIndent + ". "
)

// maxTurnBytes caps a turn and an accumulating continuation. Tests shrink
// it.
var maxTurnBytes = constants.MaxCLIInputSize

// errInterrupted is the cause a phase of the loop ends with when SIGINT
// ends it.
var errInterrupted = errors.New("interrupted")

// replSignals turns the signals a loop handles into ends of contexts, and
// stays installed across turns. SIGINT ends the phase the loop is in, a
// turn or a prompt, and the loop goes on. SIGTERM, SIGHUP, and SIGQUIT end the
// process's context. This ends the phase too, and the loop stops once the turn
// has written what it must.
type replSignals struct {
	process    context.Context
	endProcess context.CancelCauseFunc
	signals    chan os.Signal
	done       chan struct{}

	mu    sync.Mutex
	phase context.CancelCauseFunc
	// phaseID numbers the phases, so a phase that ends clears only itself.
	phaseID int
	// pending is an interrupt that arrived between phases; it ends the next
	// phase as that begins.
	pending bool
}

// newREPLSignals makes the phases a loop runs in, with no handler
// installed; tests deliver the signals themselves.
func newREPLSignals() *replSignals {
	s := &replSignals{signals: make(chan os.Signal, 4), done: make(chan struct{})}
	s.process, s.endProcess = context.WithCancelCause(context.Background())
	return s
}

// watchREPLSignals catches interrupts and termination before terminal editing
// starts. In particular, SIGQUIT must unwind the terminal's deferred cleanup.
func watchREPLSignals() *replSignals {
	s := newREPLSignals()
	signal.Notify(s.signals, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGQUIT)
	go func() {
		for {
			select {
			case sig := <-s.signals:
				if sig == os.Interrupt {
					s.interrupt()
					continue
				}
				s.terminate(sig)
			case <-s.done:
				return
			}
		}
	}()
	return s
}

// terminate ends the process's context, which a loop stops at.
func (s *replSignals) terminate(sig os.Signal) {
	s.endProcess(fmt.Errorf("stopped by %v: %w", sig, context.Canceled))
}

func (s *replSignals) interrupt() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.phase != nil {
		s.phase(errInterrupted)
		return
	}
	s.pending = true
}

// begin starts a phase and returns its context, which SIGINT ends, and a
// function that ends the phase.
func (s *replSignals) begin() (context.Context, func()) {
	ctx, cancel := context.WithCancelCause(s.process)
	s.mu.Lock()
	s.phaseID++
	id := s.phaseID
	s.phase = cancel
	if s.pending {
		s.pending = false
		cancel(errInterrupted)
	}
	s.mu.Unlock()
	return ctx, func() {
		s.mu.Lock()
		if s.phaseID == id {
			s.phase = nil
		}
		s.mu.Unlock()
		cancel(nil)
	}
}

// ended returns why the process is stopping, or nil.
func (s *replSignals) ended() error {
	if s.process.Err() == nil {
		return nil
	}
	return context.Cause(s.process)
}

func (s *replSignals) stop() {
	signal.Stop(s.signals)
	select {
	case <-s.done:
	default:
		close(s.done)
	}
}

// replDiagnostics chooses where a loop shows its prompt, notes, thinking
// summaries, tool transcript, and questions: stderr, or the controlling
// terminal when standard input is a terminal and stderr is not, the way the
// approval question's stream is chosen, so a redirected stderr still shows
// the prompt.
func replDiagnostics(stdinTerminal bool) (io.Writer, func()) {
	if !stdinTerminal || isTerminalFile(os.Stderr) {
		return os.Stderr, func() {}
	}
	tty, err := os.OpenFile("/dev/tty", os.O_WRONLY, 0)
	if err != nil {
		return os.Stderr, func() {}
	}
	return tty, func() { _ = tty.Close() }
}

// replScreen follows what was shown last on a terminal that the answers on
// stdout and the diagnostic stream share, so a prompt can start below an
// answer, with an empty line between them, as the presenter keeps a note
// off an answer. The answers themselves pass unchanged.
type replScreen struct {
	mu           sync.Mutex
	statusOut    io.Writer
	status       terminalArea
	inlineStatus bool
	columns      func() int
	// answerLast reports that an answer was shown last, and newlines counts
	// the newlines what was shown last ends with, up to two. wrote reports
	// that anything was shown at all.
	answerLast bool
	newlines   int
	wrote      bool
}

func (s *replScreen) writer(w io.Writer, answer bool) io.Writer {
	return screenWriter{w: w, screen: s, answer: answer}
}

// separateAnswer writes to diag the newlines that put an empty line below
// an answer shown last.
func (s *replScreen) separateAnswer(diag io.Writer) {
	s.mu.Lock()
	missing := 0
	if s.answerLast && s.newlines < 2 {
		missing = 2 - s.newlines
	}
	s.mu.Unlock()
	if missing > 0 {
		_, _ = io.WriteString(diag, strings.Repeat("\n", missing))
	}
}

type screenWriter struct {
	w      io.Writer
	screen *replScreen
	answer bool
}

func (w screenWriter) Write(p []byte) (int, error) {
	s := w.screen
	s.mu.Lock()
	defer s.mu.Unlock()
	s.clearStatusLocked()
	n, err := w.w.Write(p)
	if n > 0 {
		s.wrote = true
		if s.answerLast != w.answer {
			s.answerLast, s.newlines = w.answer, 0
		}
		for _, b := range p[:n] {
			if b != '\n' {
				s.newlines = 0
			} else if s.newlines < 2 {
				s.newlines++
			}
		}
	}
	return n, err
}

// turnRead is how reading a turn ended.
type turnRead int

const (
	// readTurnText is a turn to send.
	readTurnText turnRead = iota
	// readEnd is the end of input at a fresh prompt.
	readEnd
	// readEndInsideTurn is the end of input inside an unfinished turn: a
	// continuation, or text that Ctrl-D delivered without a newline.
	readEndInsideTurn
	// readInterrupted is an interrupt at a fresh prompt.
	readInterrupted
	// readInterruptedInsideTurn is an interrupt that discarded an
	// unfinished turn.
	readInterruptedInsideTurn
	// readEdit stages an unfinished terminal turn for /ed.
	readEdit
	// readTooLong reports a complete oversized submission, continuations drained.
	readTooLong
)

// readTurn reads one turn under the input contract. A line ending in a
// single backslash continues the turn, and a doubled backslash there ends it
// with one literal backslash. An empty line at a fresh prompt sends nothing
// and prompts again; inside a continuation it is an empty line of the turn.
// The turn is the lines as typed, joined by newlines; one that is all
// whitespace is not sent unless allowEmpty admits an image-only turn.
// A turn is capped at maxTurnBytes, the size a
// single run accepts: a longer one is discarded once it ends, and the loop
// prompts again; a line longer than that keeps its tail, so the end of the
// turn is still found. The rules read only typed text: the editor keeps a
// bracketed paste or a recall as it came, and without the editor pasted
// lines are read like typed ones.
// show displays a prompt, note reports a discarded turn, and consumed hears
// of every line read, sent or not.
func readTurn(ctx context.Context, input *inputOwner, show func(prompt string), note func(format string, args ...interface{}), consumed func(), allowEmpty bool) (string, turnRead, error) {
	for {
		text, how, err := readTextTurn(ctx, input.readLineUnder, input.terminal, show, consumed, allowEmpty)
		if err != nil || how != readTooLong {
			return text, how, err
		}
		note("Discarded a turn longer than %d bytes.", maxTurnBytes)
	}
}

// readTextTurn is shared by normal prompts and tool approval input. The caller
// owns any initial approval flush and decides whether to reprompt after rejection.
func readTextTurn(ctx context.Context, read func(context.Context, int) (inputLine, error), terminal bool, show func(string), consumed func(), allowEmpty bool) (string, turnRead, error) {
	var lines []string
	// size is the length of the turn so far: its lines and the newlines
	// between them.
	size := 0
	discarding := false
	// escaped reports that the first line starts with a slash the reader
	// added, which the command layer removes and the turn does not hold.
	escaped := false
	for {
		prompt := freshPrompt
		if lines != nil || discarding {
			prompt = continuationPrompt
		}
		show(prompt)
		// Room for a backslash that continues the turn and a carriage
		// return, which are not part of the turn.
		line, err := read(ctx, maxTurnBytes+2)
		if err != nil {
			if errors.Is(context.Cause(ctx), errInterrupted) {
				if lines != nil || discarding || line.text != "" || line.tooLong {
					return "", readInterruptedInsideTurn, nil
				}
				return "", readInterrupted, nil
			}
			return "", readEnd, err
		}
		if line.eof {
			if lines != nil || discarding || line.text != "" || line.tooLong {
				return "", readEndInsideTurn, nil
			}
			return "", readEnd, nil
		}
		consumed()
		if terminal && lines != nil && !discarding && !line.tooLong && !line.keptStart && strings.TrimSuffix(line.text, "\r") == "/ed" {
			turn := strings.Join(lines, "\n")
			if escaped {
				turn = turn[1:]
			}
			return turn, readEdit, nil
		}

		text, continues, lineEscaped := turnLine(line, lines == nil)
		grown := len(text)
		if lines != nil {
			grown += size + 1
		} else if lineEscaped {
			// Keep the reader's escape for command interpretation, but do
			// not count that synthetic byte toward the prompt's limit.
			grown--
		}
		if line.tooLong || grown > maxTurnBytes {
			discarding = true
			lines, size = nil, 0
		}
		if discarding {
			if !continues {
				return "", readTooLong, nil
			}
			continue
		}
		if !allowEmpty && lines == nil && !continues && strings.TrimSpace(text) == "" {
			continue
		}
		if lines == nil {
			escaped = lineEscaped
		}
		lines = append(lines, text)
		size = grown
		if continues {
			continue
		}
		turn := strings.Join(lines, "\n")
		lines, size = nil, 0
		if strings.TrimSpace(turn) == "" {
			if allowEmpty {
				return "", readTurnText, nil
			}
			continue
		}
		return turn, readTurnText, nil
	}
}

// turnLine applies the input contract to one line of a turn, its first or a
// continuation. Only typed text follows the rules: text pasted or recalled is
// sent as it came, so its backslashes never continue the turn and its slashes
// are never a command or an escape. The command layer reads the first line,
// so one that starts with a kept slash gets an escape of the reader's own;
// escaped reports that slash, or recall's, which the turn does not hold.
func turnLine(line inputLine, first bool) (text string, continues, escaped bool) {
	// A line too long keeps its tail, where the marker is.
	raw := line.text
	if line.tooLong {
		raw = line.tail
	}
	typedFrom := min(line.typedFrom, len(raw))
	end, continues := continuationMarker(strings.TrimSuffix(raw[typedFrom:], "\r"))
	text = raw[:typedFrom] + end
	switch {
	case line.tooLong:
		// Only the marker matters in a line that is discarded.
	case first && line.escapedSlash && strings.HasPrefix(text, "//"):
		escaped = true
	case first && line.keptStart && strings.HasPrefix(text, "/"):
		text, escaped = "/"+text, true
	case !first && !line.keptStart && strings.HasPrefix(text, "//"):
		// History's escape reads as typed, so it goes the same way.
		text = text[1:]
	}
	return text, continues, escaped
}

// continuationMarker reads the end of a line: a single backslash there
// continues the turn and is dropped, and a doubled one ends the turn with
// one backslash.
func continuationMarker(text string) (string, bool) {
	switch {
	case strings.HasSuffix(text, `\\`):
		return text[:len(text)-1], false
	case strings.HasSuffix(text, `\`):
		return text[:len(text)-1], true
	}
	return text, false
}

// runREPL connects the MCP servers, sets up the loop's streams, ends the
// startup phase, and holds the conversation.
func runREPL(ctx context.Context, endStartup func(), signals *replSignals, cfg *config.Config, opts core.RequestOptions, input *inputOwner, logDir string) (retErr error) {
	stream, closeDiag := replDiagnostics(input.terminal)
	defer closeDiag()
	screen := &replScreen{}
	if input.terminal {
		screen.statusOut = stream
	}
	diag := screen.writer(turnOutput{stream, signals.endProcess}, false)
	notifier := ui.NewREPLNotifier(diag)
	// Run after terminal/host cleanup, but before closing the selected stream.
	// The caller may have a redirected stderr and must not report this again.
	defer func() { retErr = reportError(notifier, retErr) }()
	// The servers' tools are applied to the options once; each turn takes
	// a copy of the result.
	host, err := connectMCPServers(ctx, cfg, &opts, notifier, input.terminal)
	if err != nil {
		return err
	}
	if host != nil {
		defer host.Close()
	}
	if err := signals.ended(); err != nil {
		return err
	}
	endStartup()

	// Everything the operator sees but the answers goes to diag: the tool
	// transcript and the questions too, which a single run sends to the
	// approval stream the same choice picks.
	env := &turnEnv{
		cfg:             cfg,
		store:           openStore(cfg),
		notifier:        notifier,
		toolUI:          tools.NewCLIToolUIWithOptions(notifier, tools.Options{ShowPrograms: true}),
		logDir:          logDir,
		pendingToolMode: session.PendingToolExecute,
		stdout:          os.Stdout,
		stderr:          diag,
		answersOnScreen: true,
	}
	if input.terminal {
		approver := newApprover(notifier, input)
		approver.quietCancel = true
		env.approver = approver
	}
	defer env.reportTotals()
	loop := &replLoop{
		env:      env,
		base:     opts,
		input:    input,
		signals:  signals,
		diag:     diag,
		screen:   screen,
		terminal: input.terminal,
		images:   opts.Images,
	}
	if input.terminal {
		env.progress = &turnProgress{screen: screen}
		notifier.SetElapsedSource(env.progress.elapsed)
		// The tool transcript quotes its blocks and shortens long output;
		// /show last prints a round's output in full.
		toolNotifier := ui.NewREPLNotifier(squeezedWriter{w: diag, screen: screen})
		env.toolUI = &replToolUI{
			CLIToolUI: tools.NewCLIToolUIWithOptions(toolNotifier, tools.Options{
				ShortOutput:  true,
				KeepOutput:   loop.kept.keep,
				ShowPrograms: true,
			}),
			loop: loop,
		}
		env.quoteThinking = true
	}
	if f, ok := stream.(*os.File); ok && input.terminal && isTerminalFile(f) {
		if _, err := input.enableEditing(diag, &loop.history); err != nil {
			return fmt.Errorf("enable terminal editing: %w", err)
		}
		// Restore while the diagnostic terminal is still open, including when
		// stderr was redirected and replDiagnostics opened /dev/tty.
		defer func() {
			if err := input.disableEditing(); err != nil {
				retErr = errors.Join(retErr, fmt.Errorf("restore terminal: %w", err))
			}
		}()
		if terminal, ok := input.term.(interface{ columns() int }); ok {
			screen.columns = terminal.columns
			env.columns = terminal.columns
			if ui, ok := env.toolUI.(*replToolUI); ok {
				ui.Options.Columns = terminal.columns
			}
		}
		input.onInterruptEcho(loop.interruptEchoed.Store)
		// Recall reaches the prompts and commands of earlier REPLs.
		loadHistoryFile(&loop.history, env.store.Dir(), notifier.Warnf)
	}
	screen.inlineStatus = input.editing
	if approver, ok := env.approver.(*cliApprover); ok {
		approver.history = &loop.history
		approver.stop = signals.endProcess
		approver.bell = &loop.bell
		approver.columns = env.columns
		approver.showOutput = loop.showOutput
	}
	if isTerminalFile(os.Stdout) {
		env.stdout = screen.writer(os.Stdout, true)
	} else {
		loop.answers = &separatedAnswers{out: turnOutput{os.Stdout, signals.endProcess}}
		env.stdout = loop.answers
		env.answersOnScreen = false
	}
	return loop.run()
}

// replLoop is a conversation held by one process: turns read from standard
// input until it ends, each continuing from where the previous one left
// the session.
type replLoop struct {
	env     *turnEnv
	base    core.RequestOptions
	input   *inputOwner
	signals *replSignals
	// diag is where the prompt goes, shown only when standard input is a
	// terminal.
	diag     io.Writer
	terminal bool
	// answers separates the answers on a stdout that is not a terminal; nil
	// otherwise.
	answers *separatedAnswers
	// screen follows what diag showed last, and the answers too when stdout
	// shares diag's terminal.
	screen *replScreen
	// from is the session the loop continues, at the message its next turn
	// follows, and keeps the history it has read; nil while the loop has no
	// session yet.
	from *session.Session
	// compactHandoff names the head whose notebook handoff finished. A
	// retry there can retry the checkpoint without updating the notes again.
	compactHandoff session.Ref
	// saved reports that the loop saved a message, which the notice at its
	// end names.
	saved bool
	// awaiting reports that the message the loop continues from awaits an
	// answer, at the start or after a turn that failed to get it, and no
	// turn has been sent since: an empty line asks for the answer.
	awaiting bool
	// images are the -image attachments, kept until a turn's user message
	// carries them into the session.
	images []core.ImageBlock
	// armed reports that the last thing that happened was an interrupt, so
	// another at an idle prompt ends the loop.
	armed bool
	// history holds prompt and command text, from this invocation and, on a
	// terminal, earlier ones; image bytes remain in the session or in images
	// until the next committed user turn.
	history replHistory
	// shownSession suppresses repeated notes as the session head advances.
	shownSession string
	// draft is text returned by /ed, held until an explicit submission.
	draft       string
	failedTurns int
	hideUsage   bool
	// bell rings the terminal when a turn ends, as /bell asks.
	bell bool
	// kept holds the outputs the transcript shortened, for /show output.
	kept keptOutputs

	// turnMu guards turnCtx, the context of the turn in progress, which the
	// tool transcript reads from the executor's goroutines.
	turnMu  sync.Mutex
	turnCtx context.Context
	// interruptEchoed records that the ^C of the current turn's interrupt
	// is on screen. A terminal in editing mode echoes nothing itself.
	interruptEchoed atomic.Bool
}

// echoInterrupt shows the ^C of an interrupted turn once, before the first
// output that follows the interrupt.
func (l *replLoop) echoInterrupt() {
	l.turnMu.Lock()
	ctx := l.turnCtx
	l.turnMu.Unlock()
	if ctx == nil || !errors.Is(context.Cause(ctx), errInterrupted) || !l.input.editing {
		return
	}
	if l.interruptEchoed.CompareAndSwap(false, true) {
		l.env.notifier.Promptf("^C\n")
	}
}

// run holds the conversation: the tool calls pending where it starts are
// resolved first, then a turn is sent for every line read, until the end of
// input or a second interrupt at an idle prompt. When the start point awaits
// an answer, an empty first line asks for it. It returns an error when the
// loop cannot go on.
func (l *replLoop) run() (err error) {
	defer func() {
		if err == nil && !l.terminal && l.failedTurns > 0 {
			err = fmt.Errorf("%d REPL turn(s) failed; see diagnostics above", l.failedTurns)
		}
	}()
	l.showStartup()
	if err := l.prepareStart(); err != nil {
		return err
	}

	for {
		if err := l.signals.ended(); err != nil {
			return err
		}
		text, how, err := l.readTurn()
		if err != nil {
			if ended := l.signals.ended(); ended != nil {
				return ended
			}
			return err
		}
		switch how {
		case readEnd:
			l.closePromptLine()
			l.leave()
			return nil
		case readEndInsideTurn:
			l.closePromptLine()
			l.env.notifier.Infof("Input ended inside an unfinished turn, which was not sent.")
			l.leave()
			return nil
		case readInterruptedInsideTurn:
			l.closePromptLine()
			l.draft = ""
			l.env.notifier.Infof("Discarded the unfinished turn.")
			l.armed = false
			continue
		case readInterrupted:
			if err := l.signals.ended(); err != nil {
				return err
			}
			l.closePromptLine()
			if l.draft != "" {
				l.draft, l.armed = "", false
				l.env.notifier.Infof("Discarded the draft.")
				continue
			}
			if l.armed {
				l.leave()
				return nil
			}
			l.armed = true
			l.env.notifier.Infof("Press Ctrl-C again at the prompt, or Ctrl-D, to exit.")
			continue
		case readEdit:
			l.closePromptLine()
			if len(l.draft)+len(text) > maxTurnBytes {
				l.env.notifier.Errorf("Draft plus input is longer than %d bytes; kept the existing draft.", maxTurnBytes)
				continue
			}
			l.draft += text
			l.editDraft("")
			continue
		}
		// Pasted lines may already have been echoed before this prompt.
		// End the prompt line before showing the submitted turn or a command's
		// output, so both remain clear with queued input.
		l.closePromptLine()
		l.armed = false
		if isREPLCommand(text) && l.terminal {
			l.history.addCommand(text)
		}
		action := l.interpretInput(text)
		if action.exit {
			l.leave()
			return nil
		}
		if action.compact {
			if stop := l.runCompact(); stop != nil {
				return stop
			}
			continue
		}
		if !action.send {
			continue
		}
		if len(l.draft)+len(action.text) > maxTurnBytes {
			l.env.notifier.Errorf("Draft plus input is longer than %d bytes; kept the existing draft.", maxTurnBytes)
			continue
		}
		action.text = l.draft + action.text
		l.draft = ""
		turn := session.Turn{Prompt: action.text, Images: l.images, Developer: l.base.Developer}
		if strings.TrimSpace(action.text) == "" {
			if l.awaiting {
				// The first input decides: an empty line asks for the
				// answer the start point awaits, and a queued instruction
				// and images wait for the first new user turn.
				turn = session.Turn{}
			} else if len(l.images) == 0 {
				continue
			}
		}
		l.history.add(turn.Prompt)
		ctx, end := l.signals.begin()
		_, stop := l.submitTurn(ctx, turn)
		end()
		if stop != nil {
			return stop
		}
	}
}

func (l *replLoop) readTurn() (string, turnRead, error) {
	if l.terminal {
		if pending := l.pendingDescription(); pending != "" {
			l.env.notifier.Promptf("Pending: %s\n", pending)
		}
	}
	ctx, end := l.signals.begin()
	defer end()
	// Every line read disarms an interrupt, whether it is sent or not.
	return readTurn(ctx, l.input, l.showPrompt, l.env.notifier.Infof, func() { l.armed = false }, l.awaiting || len(l.images) > 0 || strings.TrimSpace(l.draft) != "")
}

func (l *replLoop) showPrompt(prompt string) {
	if !l.terminal {
		return
	}
	if l.screen != nil {
		l.screen.separateAnswer(l.diag)
	}
	// An empty line above each fresh prompt marks where a turn begins.
	if prompt == freshPrompt && l.screen != nil && l.screen.trailingNewlines() < 2 {
		_, _ = io.WriteString(l.diag, "\n")
	}
	l.input.setPrompt(prompt)
	_, _ = io.WriteString(l.diag, prompt)
}

// endLine ends the line the screen was left on, if one is open.
func (l *replLoop) endLine() {
	if l.screen != nil && l.screen.trailingNewlines() > 0 {
		return
	}
	_, _ = io.WriteString(l.diag, "\n")
}

// closePromptLine ends the line a prompt left open, where an interrupt or
// the end of input found it: the terminal echoed ^C there, or nothing.
func (l *replLoop) closePromptLine() {
	if l.terminal {
		_, _ = io.WriteString(l.diag, "\n")
	}
}

// prepareStart resolves the tool calls pending where the loop starts and
// saves their results before the first prompt, then says when the start
// point awaits an answer, which an empty first line asks for. A failure to
// resolve is reported, and the first turn resolves the calls again.
func (l *replLoop) prepareStart() error {
	start := l.env.cfg.Start
	if start.Session == "" {
		return nil
	}
	ctx, end := l.signals.begin()
	defer end()
	sess, err := l.env.store.Session(start)
	if err != nil {
		return err
	}
	l.showSession(sess)
	resolution, err := sess.ResolvePending(ctx, l.base, logger.From(ctx), l.env.notifier, l.env.toolUI, l.env.approver, func(calls []core.ToolCall) error {
		return bindPendingHistory(ctx, l.env, l.base, sess, calls)
	})
	// The first turn continues the session read here, without reading it
	// again.
	l.from = sess
	l.saved = resolution.Committed
	if err != nil {
		l.failedTurns++
		l.env.notifier.Errorf("%v", err)
	}
	if ended := l.signals.ended(); ended != nil {
		return ended
	}
	awaits, err := sess.AwaitsAnswer()
	if err != nil {
		return err
	}
	if l.awaiting = awaits; awaits {
		l.env.notifier.Infof("Message %s awaits an answer: an empty first line asks for it, and text starts a new turn after it.", sess.Ref())
	}
	return nil
}

// submitTurn reports whether the turn succeeded and whether the
// loop must stop. A recoverable failure returns to the prompt.
func (l *replLoop) submitTurn(ctx context.Context, turn session.Turn) (bool, error) {
	l.awaiting = false
	out, err := l.runTurn(ctx, turn)
	if stop := l.finishTurn(out, err); stop != nil {
		return false, stop
	}
	if err != nil {
		l.awaitAgain()
		return false, nil
	}
	return true, nil
}

// runTurn continues from the session the loop holds and records what the
// turn saved, including whether it consumed queued images or instructions.
func (l *replLoop) runTurn(ctx context.Context, turn session.Turn) (turnOutcome, error) {
	if notifier, ok := l.env.notifier.(interface{ BeginTurn() }); ok {
		notifier.BeginTurn()
	}
	in := turnInput{text: turn.Prompt}
	l.showTurn(in, turn.Images)
	opts := l.base
	opts.Developer, opts.Images = turn.Developer, turn.Images
	if l.from != nil {
		from := *l.from
		in.from = &from
	}
	l.interruptEchoed.Store(false)
	l.turnMu.Lock()
	l.turnCtx = ctx
	l.turnMu.Unlock()
	out, err := runTurn(ctx, l.env, opts, in)
	if err != nil && errors.Is(context.Cause(ctx), errInterrupted) {
		err = fmt.Errorf("%w: %w", errInterrupted, err)
	}
	l.turnMu.Lock()
	l.turnCtx = nil
	l.turnMu.Unlock()
	if l.bell && l.terminal {
		l.env.notifier.Promptf("\a")
	}
	if l.answers != nil {
		l.answers.endTurn()
	}
	if out.Session != nil {
		l.from, l.saved = out.Session, true
	}
	if out.PlanCommitted {
		// The new user turn carried the queued instruction and images.
		if opts.Developer != "" {
			l.base.Developer = ""
		}
		if len(turn.Images) > 0 {
			l.images = nil
		}
	}
	return out, err
}

// finishTurn reports how a turn ended and returns an error when the loop
// must stop: the process is stopping, or the turn showed an answer the
// session does not hold, which the next turn would continue without.
func (l *replLoop) finishTurn(out turnOutcome, err error) error {
	if out.UnsavedAnswer != nil {
		l.separateAnswer()
		var partial *session.SaveError
		if out.Session == nil || errors.As(out.UnsavedAnswer, &partial) {
			return fmt.Errorf("answer could not be saved; stopped to keep the next turn from losing context: %w", out.UnsavedAnswer)
		}
		return fmt.Errorf("answer could not be saved; stopped to keep the next turn from losing context: %w; saved through %s; resume there with empty input to get its answer", out.UnsavedAnswer, describeHead(out.Session))
	}
	if err != nil {
		l.failedTurns++
		l.separateAnswer()
	}
	switch {
	case err == nil:
	case errors.Is(err, errInterrupted):
		if !l.input.editing {
			// The terminal echoed ^C where the interrupt found the cursor.
			l.closePromptLine()
		} else {
			// In editing mode the editor or the tool transcript may have
			// shown the ^C already; it appears once either way.
			if l.interruptEchoed.CompareAndSwap(false, true) {
				l.env.notifier.Promptf("^C")
			}
			l.endLine()
		}
		l.armed = true
		l.env.notifier.Infof("Turn cancelled; %s.", describeSaved(out))
	case l.signals.ended() != nil:
		l.closePromptLine()
		l.env.notifier.Infof("Turn stopped; %s.", describeSaved(out))
	default:
		l.env.notifier.Errorf("%v", err)
		if out.Session != nil {
			l.env.notifier.Infof("%s.", describeSaved(out))
		}
	}
	l.showSession(out.Session)
	return l.signals.ended()
}

// awaitAgain makes an empty line ask again for an answer a failed turn did
// not get, when the message the loop continues from still awaits one.
func (l *replLoop) awaitAgain() {
	at := l.current()
	if at.Message == "" {
		return
	}
	sess := l.from
	if sess == nil {
		var err error
		if sess, err = l.env.store.Session(at); err != nil {
			return
		}
	}
	if awaits, err := sess.AwaitsAnswer(); err == nil && awaits {
		l.awaiting = true
		l.env.notifier.Infof("Message %s still awaits an answer: an empty line asks for it.", at)
	}
}

// describeSaved says what a turn left in the session.
func describeSaved(out turnOutcome) string {
	if out.Session == nil {
		return "nothing was saved"
	}
	saved := describeHead(out.Session)
	if out.PartialAnswer {
		saved = strings.Replace(saved, ", assistant response", ", partial assistant response", 1)
	}
	return "saved through " + saved
}
