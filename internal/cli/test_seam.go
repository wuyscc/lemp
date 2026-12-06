package cli

import (
	"github.com/spf13/cobra"

	"meow/internal/core/sys"
)

// TestEnvOptions configures a fake host environment for external test packages
// (such as tests/parity) without exposing cliEnv internals.
type TestEnvOptions struct {
	Root   string
	Env    map[string]string
	TTY    bool
	NumCPU int
	Runner sys.Runner
}

// WithTestEnv replaces openEnv and geteuid for the duration of the returned
// cleanup function. Intended for tests outside package cli.
func WithTestEnv(opts TestEnvOptions) func() {
	origOpen := openEnv
	origEuid := geteuid
	geteuid = func() int { return 0 }
	getenv := func(k string) string {
		if opts.Env != nil {
			if v, ok := opts.Env[k]; ok {
				return v
			}
		}
		return ""
	}
	openEnv = func(cmd *cobra.Command, needRoot bool) (*cliEnv, error) {
		e, err := newCLIEnvWithRunner(cmd, opts.Root, getenv, opts.Runner)
		if err != nil {
			return nil, err
		}
		e.isTTY = func() bool { return opts.TTY }
		if opts.NumCPU > 0 {
			n := opts.NumCPU
			e.numCPU = func() int { return n }
		} else {
			e.numCPU = func() int { return 2 }
		}
		return e, nil
	}
	return func() {
		openEnv = origOpen
		geteuid = origEuid
	}
}
