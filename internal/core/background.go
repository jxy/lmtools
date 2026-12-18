package core

import (
	"context"
	"encoding/json"
	"fmt"
	"lmtools/internal/errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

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
	files    []commandFileClaim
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

func (jobs *commandJobs) files() []commandFileClaim {
	var files []commandFileClaim
	for _, j := range jobs.list {
		if !j.finished() {
			files = append(files, j.files...)
		}
	}
	return files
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

func (e *Executor) releaseSlot() {
	if e.slots != nil {
		<-e.slots
	}
}

// ExecutePending finishes a recovered batch before a new turn can begin.
// Keep the original arguments for approval but join any newly started
// command here. A prior process's job IDs cannot control new jobs.
func (e *Executor) ExecutePending(ctx context.Context, calls []ToolCall, ui ToolUI) []ToolResult {
	e.recovering = true
	defer func() { e.recovering = false }()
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
		files: commandFileClaims(exec.args), limit: min(capture.shown, 4096),
	}
	go func() {
		j.result = e.runCommand(ctx, exec, capture, j)
		cancel()
		e.releaseSlot()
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
		return ToolResult{ID: id, Code: errors.ErrCodeCancelled, Error: ctx.Err().Error()}
	case <-j.done:
		j.reported.Store(true)
		r := j.result
		r.ID = id
		return r
	}
}
