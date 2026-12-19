package core

import (
	"context"
	"encoding/json"
	"fmt"
	"lmtools/internal/errors"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// HasJobControl reports whether the selected tools allow background commands.
func HasJobControl(tools []ToolDefinition) bool {
	return slices.ContainsFunc(tools, func(t ToolDefinition) bool { return t.Name == JobControlToolName })
}

// Only launches within one batch can overlap registration. A control
// always refers to a job from an earlier batch in the same turn.
type commandJobs struct {
	mu   sync.Mutex
	list []*commandJob
}

type commandJob struct {
	id       int
	start    time.Time
	cancel   context.CancelFunc
	files    []commandFile
	ready    chan struct{}
	done     chan struct{}
	result   ToolResult // immutable once done closes
	reported atomic.Bool

	mu     sync.Mutex
	recent []byte
	limit  int
}

// Write keeps just the recent bytes for status while the ordinary capture
// keeps the bounded output for the final result.
func (j *commandJob) Write(p []byte) (int, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	n := len(p)
	if n >= j.limit {
		j.recent = append(j.recent[:0], p[n-j.limit:]...)
	} else {
		if drop := len(j.recent) + n - j.limit; drop > 0 {
			j.recent = slices.Delete(j.recent, 0, drop)
		}
		j.recent = append(j.recent, p...)
	}
	return n, nil
}

func (j *commandJob) finished() bool {
	select {
	case <-j.done:
		return true
	default:
		return false
	}
}

func (jobs *commandJobs) register(j *commandJob) {
	jobs.mu.Lock()
	defer jobs.mu.Unlock()
	jobs.list = append(jobs.list, j)
	j.id = len(jobs.list)
	j.start = time.Now()
	close(j.ready)
}

// Compare the files actually opened, even if a running job's path has
// been renamed or replaced since launch. Two readers can share a file.
func (jobs *commandJobs) checkFiles(opened []commandFile) error {
	if len(opened) == 0 {
		return nil
	}
	jobs.mu.Lock()
	defer jobs.mu.Unlock()
	for _, j := range jobs.list {
		for _, f := range opened {
			for _, prior := range j.files {
				// Only regular outputs are marked for truncation.
				if (f.truncate || prior.truncate) && os.SameFile(f.info, prior.info) {
					return fmt.Errorf("%q conflicts with a running background job", f.path)
				}
			}
		}
	}
	return nil
}

// IsJobNotice distinguishes an automatic follow-up from the user's task.
// A resumed request may also carry a run settings block.
func IsJobNotice(blocks []Block) bool {
	for _, b := range blocks {
		if t, ok := b.(TextBlock); ok && t.Host == "jobs" {
			return true
		}
	}
	return false
}

// A terminal control result already delivered the completion. A status
// taken while the job was running still needs a later notification.
func (jobs *commandJobs) pending() bool {
	for _, j := range jobs.list {
		if !j.reported.Load() {
			return true
		}
	}
	return false
}

// feedback runs between batches. Only host status goes in user messages.
// Process output belongs in a tool result, even when the command failed.
func (jobs *commandJobs) feedback(notifier Notifier) string {
	var lines []string
	for _, j := range jobs.list {
		if j.reported.Load() {
			continue
		}
		if !j.finished() {
			lines = append(lines, fmt.Sprintf("job %d running", j.id))
			continue
		}
		j.reported.Store(true)
		status := strings.TrimPrefix(j.result.CommandStatus, "[lmc] ")
		if status == "" || (j.result.Error != "" && strings.HasPrefix(status, "exit 0 ")) {
			status = "failed"
		}
		line := fmt.Sprintf("job %d %s", j.id, status)
		lines = append(lines, line)
		if notifier != nil {
			notifier.Infof("Background %s", line)
		}
	}
	return strings.Join(lines, ", ")
}

// If the model answered early, wait locally and continue once for the
// whole set. No provider requests or extra tool rounds while waiting.
func (jobs *commandJobs) notify(tc ToolContext) error {
	waiting := false
	for _, j := range jobs.list {
		if j.reported.Load() {
			continue
		}
		if !waiting && tc.Notifier != nil && !j.finished() {
			tc.Notifier.Infof("Waiting for background jobs to finish.")
			waiting = true
		}
		select {
		case <-tc.Ctx.Done():
			return tc.Ctx.Err()
		case <-j.done:
		}
	}
	if err := tc.Ctx.Err(); err != nil {
		return err
	}
	notice := TextBlock{Host: "jobs", Text: "[lmc] Automatic background completion: " + jobs.feedback(tc.Notifier) + ". Review the results and finish the task."}
	if err := tc.ExecCfg.Store.SaveHostMessage(tc.Ctx, notice); err != nil {
		return fmt.Errorf("save background notification: %w", err)
	}
	return nil
}

// Close stops and joins all managed commands, including on provider errors.
func (e *Executor) Close() {
	for _, j := range e.background.list {
		j.cancel()
	}
	for _, j := range e.background.list {
		<-j.done
	}
}

// ExecutePending finishes a recovered batch before a new turn can begin.
// Keep the original arguments for approval but join any newly started
// command here. A prior process's job IDs cannot control new jobs.
func (e *Executor) ExecutePending(ctx context.Context, calls []ToolCall, ui ToolUI) []ToolResult {
	e.joinLaunches = true
	defer func() { e.joinLaunches = false }()
	return e.ExecuteParallel(ctx, calls, ui)
}

func (e *Executor) startJob(ctx context.Context, exec preparedExecution) ToolResult {
	ctx, cancel := context.WithCancel(ctx)
	capture := e.capture(exec.call)
	// The launch is journaled in this round. Its directory must be
	// resolved before the round releases the invocation lock.
	if capture.directory != nil {
		dir, err := capture.directory()
		capture.directory = func() (string, error) { return dir, err }
	}
	j := &commandJob{
		cancel: cancel, ready: make(chan struct{}), done: make(chan struct{}),
		limit: min(capture.shown, 4096),
	}
	go func() {
		j.result = e.runCommand(ctx, exec, capture, j)
		cancel()
		if j.id != 0 {
			// Release the file claims before another call can take the slot.
			e.background.mu.Lock()
			j.files = nil
			e.background.mu.Unlock()
			<-e.slots
		}
		close(j.done)
		if j.id == 0 {
			close(j.ready)
		}
	}()
	<-j.ready
	if j.id == 0 {
		return j.result
	}
	return ToolResult{ID: exec.id, BackgroundJob: j.id, Output: fmt.Sprintf("[lmc] background job %d started", j.id)}
}

type jobControl struct {
	ID     int    `json:"id"`
	Action string `json:"action"`
	job    *commandJob
}

func (e *Executor) prepareJobControl(call ToolCall) (preparedExecution, ToolResult, bool) {
	var c jobControl
	result := ToolResult{ID: call.ID, Code: errors.ErrCodeInvalidInput}
	switch {
	case slices.Contains(e.excluded, UniversalCommandToolName):
		result.Error = "job control requires universal_command"
	case json.Unmarshal(call.Args, &c) != nil || c.ID < 1 || (c.Action != "status" && c.Action != "wait" && c.Action != "cancel"):
		result.Error = "expected a positive job id and action status, wait or cancel"
	case c.ID > len(e.background.list):
		result.Error = fmt.Sprintf("no job %d in this turn", c.ID)
	default:
		c.job = e.background.list[c.ID-1]
		return preparedExecution{id: call.ID, control: &c}, ToolResult{ID: call.ID}, true
	}
	return preparedExecution{}, result, false
}

func (c *jobControl) run(ctx context.Context, id string) ToolResult {
	j := c.job
	if c.Action == "status" && !j.finished() {
		j.mu.Lock()
		defer j.mu.Unlock()
		return ToolResult{ID: id, Output: fmt.Sprintf("[lmc] job %d running for %s\n%s", j.id, time.Since(j.start).Round(time.Second), strings.ToValidUTF8(string(j.recent), "?"))}
	}
	if c.Action == "cancel" {
		j.cancel()
	}
	select {
	case <-ctx.Done():
		// The turn still saves this call. Include output from the
		// termination handler along with the command's actual status.
		j.cancel()
		<-j.done
	case <-j.done:
	}
	j.reported.Store(true)
	r := j.result
	r.ID = id
	return r
}
