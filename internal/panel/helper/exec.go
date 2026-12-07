package helper

import "meow/internal/core/sys"

// helperEnv is the fixed minimal environment passed to helper-invoked commands.
var helperEnv = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL=C"}

// combinedOutput joins stdout and stderr from a sys.Result for callers that
// expect combined output (matching exec.Cmd.CombinedOutput).
func combinedOutput(r sys.Result) []byte {
	if len(r.Stderr) == 0 {
		return r.Stdout
	}
	if len(r.Stdout) == 0 {
		return r.Stderr
	}
	out := make([]byte, 0, len(r.Stdout)+len(r.Stderr))
	out = append(out, r.Stdout...)
	out = append(out, r.Stderr...)
	return out
}

// lineWriter splits what is written to it into lines. A carriage return
// ends a line too (progress output), a final partial line is flushed by Flush.
type lineWriter struct {
	on  func(string)
	buf []byte
}

func (w *lineWriter) Write(p []byte) (int, error) {
	for _, b := range p {
		if b == '\n' || b == '\r' {
			w.Flush()
			continue
		}
		if len(w.buf) < 8192 { // one runaway line cannot grow without bound
			w.buf = append(w.buf, b)
		}
	}
	return len(p), nil
}

func (w *lineWriter) Flush() {
	if len(w.buf) > 0 {
		w.on(string(w.buf))
		w.buf = w.buf[:0]
	}
}
