package core

import (
	"bytes"
	"os"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestBoundedViewUsesRealTail(t *testing.T) {
	for _, cap := range []int64{2000, 1 << 20} {
		tmp := &TempCaptures{}
		defer tmp.Close()
		e := Executor{shown: 40000, maxOutputSize: cap, captures: tmp}
		input := []byte("header\n" + strings.Repeat("中", 1000000) + "\nFINAL-SUMMARY-LINE")
		for _, step := range []int{8191, len(input)} {
			w := e.capture(ToolCall{})
			for pos := 0; pos < len(input); pos += step {
				_, _ = w.Write(input[pos:min(pos+step, len(input))])
			}
			var r ToolResult
			w.finish(&r)
			data, err := os.ReadFile(r.Capture.Path)
			if err != nil || !bytes.Equal(data, input[:cap]) || !utf8.ValidString(r.Output) || len(r.Output) > min(40000, int(cap)) || !strings.HasSuffix(r.ShownOutput(), "FINAL-SUMMARY-LINE") || !strings.Contains(r.ShownOutput(), "holds the first") {
				t.Fatal(err, r.Capture)
			}
			if err := tmp.Close(); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(r.Capture.Path); !os.IsNotExist(err) {
				t.Fatal("capture survived cleanup")
			}
		}
	}
}

func TestRollingTailAcrossWrites(t *testing.T) {
	for n := 1; n <= 40; n++ {
		w := outputCapture{cap: n + 1, shown: n}
		raw := strings.Repeat("0123456789", 18)
		for _, b := range []byte(raw) {
			_, _ = w.Write([]byte{b})
		}
		var r ToolResult
		w.finish(&r)
		if r.Output != raw[:n/2]+raw[len(raw)-(n+1)/2:] {
			t.Fatalf("%d %s", n, r.Output)
		}
	}
}
