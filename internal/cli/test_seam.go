package cli

import (
	"io"
	"sync"

	"github.com/spf13/cobra"

	"meow/internal/core/resolver"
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

// Host converts TestEnvOptions into a Host suitable for NewRootWith or RunWith.
func (opts TestEnvOptions) Host() Host {
	getenv := func(k string) string {
		if opts.Env != nil {
			if v, ok := opts.Env[k]; ok {
				return v
			}
		}
		return ""
	}
	tty := opts.TTY
	numCPU := opts.NumCPU
	if numCPU <= 0 {
		numCPU = 2
	}
	return Host{
		Root:     opts.Root,
		Getenv:   getenv,
		Runner:   opts.Runner,
		Geteuid:  func() int { return 0 },
		ForceTTY: &tty,
		NumCPU:   func() int { return numCPU },
		// Every name resolves, so new sites keep their www alias offline.
		LookupHost: resolver.AllResolve().LookupHost,
	}
}

// NewTestRoot builds a cobra root command configured with opts without mutating
// package-level state.
func NewTestRoot(stdout, stderr io.Writer, opts TestEnvOptions) *cobra.Command {
	return NewRootWith(stdout, stderr, opts.Host())
}

var (
	defaultTestHostMu sync.RWMutex
	defaultTestHost   *Host
)

func currentDefaultHost() Host {
	defaultTestHostMu.RLock()
	defer defaultTestHostMu.RUnlock()
	if defaultTestHost != nil {
		return *defaultTestHost
	}
	return Host{}
}

// WithTestEnv configures the default Host used by NewRoot and Run for the
// duration of the returned cleanup function. Intended for external tests (such
// as tests/parity) that invoke Run directly; internal/cli tests should pass
// Host to NewRootWith or RunWith instead.
func WithTestEnv(opts TestEnvOptions) func() {
	h := opts.Host()
	defaultTestHostMu.Lock()
	prev := defaultTestHost
	defaultTestHost = &h
	defaultTestHostMu.Unlock()
	return func() {
		defaultTestHostMu.Lock()
		defaultTestHost = prev
		defaultTestHostMu.Unlock()
	}
}
