package core

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"unicode/utf8"
)

const DefaultShownBytes = 40000

// TempCaptures owns files for the lifetime of a run without a session.
type TempCaptures struct {
	mu  sync.Mutex
	dir string
}

func (t *TempCaptures) directory() (string, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.dir != "" {
		return t.dir, nil
	}
	dir, err := os.MkdirTemp("", "lmc-output-")
	if err == nil {
		t.dir = dir
	}
	return dir, err
}

func (t *TempCaptures) Close() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.dir == "" {
		return nil
	}
	err := os.RemoveAll(t.dir)
	if err == nil {
		t.dir = ""
	}
	return err
}

// Capture describes the original stream. Output holds the two excerpts
// without the marker, so the byte limit applies to the command output.
type Capture struct {
	Omitted int64  `json:"omitted"`
	Total   int64  `json:"total"`
	Head    int    `json:"head"`
	Path    string `json:"path,omitempty"`
	Saved   int    `json:"saved"`
}

func (r ToolResult) ShownOutput() string {
	c := r.Capture
	if c == nil || c.Head < 0 || c.Head > len(r.Output) {
		return r.Output
	}
	file := "capture unavailable"
	if c.Path != "" {
		file = fmt.Sprintf("%q holds the first %d bytes", c.Path, c.Saved)
		if int64(c.Saved) == c.Total {
			file = fmt.Sprintf("%q holds all %d bytes", c.Path, c.Total)
		}
	}
	return fmt.Sprintf("%s\n[lmc] %d of %d bytes not shown, %s\n%s", r.Output[:c.Head], c.Omitted, c.Total, file, r.Output[c.Head:])
}

type outputCapture struct {
	first           bytes.Buffer
	tail            []byte
	pos, shown, cap int
	total           int64
	directory       func() (string, error)
}

func (e *Executor) capture(call ToolCall) *outputCapture {
	n := e.shown
	if n <= 0 {
		n = DefaultShownBytes
	}
	w := &outputCapture{shown: min(n, int(e.maxOutputSize)), cap: int(e.maxOutputSize)}
	if owner, ok := e.recorder.(interface {
		CaptureDir(ToolCall) (string, error)
	}); ok {
		w.directory = func() (string, error) { return owner.CaptureDir(call) }
	} else if e.captures != nil {
		w.directory = e.captures.directory
	}
	return w
}

func (w *outputCapture) Write(p []byte) (int, error) {
	n := len(p)
	w.total += int64(n)
	if left := w.cap - w.first.Len(); left > 0 {
		w.first.Write(p[:min(n, left)])
	}
	// Until the capture cap, the whole tail is also in first.
	if w.total <= int64(w.cap) || w.shown <= 0 {
		return n, nil
	}
	size := (w.shown + 1) / 2
	if w.tail == nil {
		w.tail = bytes.Clone(w.first.Bytes()[w.cap-size:])
		p = p[len(p)-int(w.total-int64(w.cap)):]
	}
	if len(p) >= size {
		copy(w.tail, p[len(p)-size:])
		w.pos = 0
		return n, nil
	}
	k := copy(w.tail[w.pos:], p)
	copy(w.tail, p[k:])
	w.pos = (w.pos + len(p)) % size
	return n, nil
}

func (w *outputCapture) finish(r *ToolResult) {
	first := w.first.Bytes()
	if w.total <= int64(w.shown) {
		r.Output = string(first)
		return
	}
	r.Truncated = true
	r.TruncatedTo = w.shown
	c := &Capture{Total: w.total}
	r.Capture = c
	if w.directory != nil {
		if dir, err := w.directory(); err == nil {
			if f, e := os.CreateTemp(dir, "output-"); e == nil {
				n, e := f.Write(first)
				closed := f.Close()
				if e == nil && closed == nil {
					c.Path, _ = filepath.Abs(f.Name())
					c.Saved = n
				} else {
					_ = os.Remove(f.Name())
				}
			}
		}
	}
	head := first[:w.shown/2]
	var tail []byte
	if w.tail != nil {
		tail = append(bytes.Clone(w.tail[w.pos:]), w.tail[:w.pos]...)
	} else {
		tail = first[len(first)-(w.shown+1)/2:]
	}
	if i := bytes.LastIndexByte(head, '\n'); i >= 0 {
		head = head[:i+1]
	}
	if len(tail) > 0 && tail[0] != '\n' {
		if i := bytes.IndexByte(tail, '\n'); i >= 0 && i < len(tail)-1 {
			tail = tail[i+1:]
		}
	}
	for len(head) > 0 && !utf8.FullRune(head[lastRuneStart(head):]) {
		head = head[:lastRuneStart(head)]
	}
	for len(tail) > 0 && !utf8.RuneStart(tail[0]) {
		tail = tail[1:]
	}
	c.Omitted = c.Total - int64(len(head)+len(tail))
	x := strings.ToValidUTF8(string(head), "?")
	c.Head = len(x)
	r.Output = x + strings.ToValidUTF8(string(tail), "?")
}

func lastRuneStart(b []byte) int {
	i := len(b) - 1
	for i > 0 && !utf8.RuneStart(b[i]) {
		i--
	}
	return i
}
