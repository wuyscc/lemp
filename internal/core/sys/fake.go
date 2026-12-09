package sys

import (
	"context"
	"io"
	"sync"
)

type fakeRule struct {
	line string
	res  Result
	err  error
}

// Fake is a Runner for tests. It is safe for concurrent use.
type Fake struct {
	mu     sync.Mutex
	rules  []fakeRule
	calls  []Cmd
	stdins [][]byte
}

// NewFake returns an empty Fake.
func NewFake() *Fake { return &Fake{} }

// On registers a canned response for the exact command line; a later On for
// the same line replaces the earlier one.
func (f *Fake) On(cmdline string, r Result, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := range f.rules {
		if f.rules[i].line == cmdline {
			f.rules[i] = fakeRule{cmdline, r, err}
			return
		}
	}
	f.rules = append(f.rules, fakeRule{cmdline, r, err})
}

// Run records the call, drains Stdin, and returns the matching response.
func (f *Fake) Run(ctx context.Context, c Cmd) (Result, error) {
	var in []byte
	if c.Stdin != nil {
		in, _ = io.ReadAll(c.Stdin)
	}
	f.mu.Lock()
	f.calls = append(f.calls, c)
	f.stdins = append(f.stdins, in)
	line := c.String()
	var matched *fakeRule
	for i := range f.rules {
		if f.rules[i].line == line {
			r := f.rules[i]
			matched = &r
			break
		}
	}
	f.mu.Unlock()
	if matched != nil {
		if c.Stdout != nil && len(matched.res.Stdout) > 0 {
			_, _ = c.Stdout.Write(matched.res.Stdout)
		}
		if c.Stderr != nil && len(matched.res.Stderr) > 0 {
			_, _ = c.Stderr.Write(matched.res.Stderr)
		}
		return matched.res, matched.err
	}
	return Result{}, nil
}

// Calls returns the recorded commands.
func (f *Fake) Calls() []Cmd {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]Cmd(nil), f.calls...)
}

// Lines returns Calls mapped through String.
func (f *Fake) Lines() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, len(f.calls))
	for i, c := range f.calls {
		out[i] = c.String()
	}
	return out
}

// Stdins returns what each call piped in, index-aligned with Calls.
func (f *Fake) Stdins() [][]byte {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([][]byte(nil), f.stdins...)
}
