package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"meow/internal/core/buildinfo"
	"meow/internal/core/distro"
	"meow/internal/core/packages"
	"meow/internal/core/secrets"
	"meow/internal/core/stack"
	"meow/internal/core/state"
	"meow/internal/core/sys"
	"meow/internal/core/ui"
	"meow/internal/core/update"
)

// Host configures the runtime host collaborators for a CLI invocation.
// Zero-valued fields fall back to real OS/process implementations.
type Host struct {
	Root     string
	Getenv   func(string) string
	Runner   sys.Runner
	Geteuid  func() int
	IsTTY    func(io.Writer) bool
	ForceTTY *bool
	NumCPU   func() int
	LookPath func(string) (string, error)
	Lookup   func(string) (int, int, error)
	// LookupHost replaces the system resolver (tests inject fakes).
	LookupHost func(ctx context.Context, host string) ([]string, error)
	// StderrIsTerminal reports whether the error stream is a terminal, which
	// allows a coloured "meow:" prefix on errors.
	StderrIsTerminal func(io.Writer) bool

	onOpen func(*cliEnv) // test-only hook within package cli
}

func defaultIsTTY(w io.Writer) bool {
	f, ok := w.(*os.File)
	if !ok {
		return false
	}
	fi, err := f.Stat()
	if err != nil {
		return false
	}
	return fi.Mode()&os.ModeCharDevice != 0
}

func (h Host) withDefaults() Host {
	if h.Root == "" {
		h.Root = "/"
	}
	if h.Getenv == nil {
		h.Getenv = os.Getenv
	}
	if h.Runner == nil {
		h.Runner = sys.Exec{}
	}
	if h.Geteuid == nil {
		h.Geteuid = os.Geteuid
	}
	if h.ForceTTY != nil {
		v := *h.ForceTTY
		h.IsTTY = func(io.Writer) bool { return v }
	} else if h.IsTTY == nil {
		h.IsTTY = defaultIsTTY
	}
	if h.NumCPU == nil {
		h.NumCPU = runtime.NumCPU
	}
	if h.LookPath == nil {
		h.LookPath = exec.LookPath
	}
	if h.StderrIsTerminal == nil {
		h.StderrIsTerminal = stderrIsTerminal
	}
	return h
}

// cliEnv holds the runtime collaborators for a single CLI invocation.
type cliEnv struct {
	ctx      context.Context
	root     string
	in       io.Reader
	out      io.Writer
	errOut   io.Writer
	dry      bool
	getenv   func(string) string
	isTTY    func() bool
	lookPath func(string) (string, error)
	readFile func(string) ([]byte, error)
	numCPU   func() int

	ui       *ui.UI
	prompter *ui.Prompter
	runner   sys.Runner
	http     *http.Client
	state    state.Store
	creds    *secrets.Store
	stack    *stack.Stack
}

func (h Host) openEnv(cmd *cobra.Command, needRoot, quietUI bool) (*cliEnv, error) {
	h = h.withDefaults()
	if needRoot && h.Geteuid() != 0 {
		return nil, errors.New("run as root")
	}
	return newCLIEnvWithHostQuiet(cmd, h, quietUI)
}

func newCLIEnvWithHost(cmd *cobra.Command, h Host) (*cliEnv, error) {
	return newCLIEnvWithHostQuiet(cmd, h, false)
}

func newCLIEnvWithHostQuiet(cmd *cobra.Command, h Host, quietUI bool) (*cliEnv, error) {
	h = h.withDefaults()
	r := sys.NewRoot(h.Root)
	root := r.String()
	hostRoot := r.IsHost()
	getenv := h.Getenv
	dry := getenv("MEOW_DRY_RUN") == "1"
	if cmd != nil && cmd.Flags().Lookup("dry-run") != nil {
		if f, err := cmd.Flags().GetBool("dry-run"); err == nil && f {
			dry = true
		}
	}
	in := cmd.InOrStdin()
	out := cmd.OutOrStdout()
	errOut := cmd.ErrOrStderr()
	runner := h.Runner
	tty := func() bool { return h.IsTTY(out) }

	logDir := r.Path("var/log/meow-lemp/cli")
	if !hostRoot || dry {
		logDir = ""
	}
	isTTY := tty()
	uiOut := out
	uiTTY := isTTY && getenv("TERM") != "dumb"
	uiColour := uiTTY && getenv("NO_COLOR") == ""
	uiUnicode := uiTTY && isUTF8Locale(getenv)
	if quietUI {
		uiOut = io.Discard
		uiTTY = false
		uiColour = false
		uiUnicode = false
	}
	u := ui.New(ui.Options{
		Out:      uiOut,
		Err:      errOut,
		LogDir:   logDir,
		DebugDir: logDir,
		TTY:      uiTTY,
		Colour:   uiColour,
		Unicode:  uiUnicode,
		DryRun:   dry,
		Version:  buildinfo.Version,
		Runner:   runner,
	})
	creds := openCredsStore(root)
	// The updater owns migration and must verify a release before mutating the host.
	if cmd.Name() != "update" {
		if err := migrateIfNeeded(cmdCtx(cmd), h, root, creds, errOut, dry); err != nil {
			return nil, err
		}
	}
	st := state.Store{
		Root:    root,
		Version: buildinfo.Version,
	}
	httpClient := &http.Client{Timeout: 30 * time.Second}
	prompter := &ui.Prompter{UI: u, In: in, Getenv: getenv}
	stk := stack.New(stack.Options{
		Root:         root,
		Runner:       runner,
		UI:           u,
		Prompter:     prompter,
		HTTP:         httpClient,
		State:        st,
		Creds:        creds,
		LookPath:     h.LookPath,
		Lookup:       h.Lookup,
		LookupHost:   h.LookupHost,
		Getenv:       getenv,
		NumCPU:       h.NumCPU,
		DryRun:       dry,
		PMAVersion:   getenv("MEOW_PMA_VERSION"),
		ACMEStaging:  getenv("MEOW_ACME_STAGING") == "1",
		SSLEmail:     getenv("MEOW_SSL_EMAIL"),
		Yes:          getenv("MEOW_YES") == "1",
		PanelURL:     getenv("MEOW_PANEL_URL"),
		RefreshCache: getenv("MEOW_REFRESH") == "1",
	})
	e := &cliEnv{
		ctx:      cmdCtx(cmd),
		root:     root,
		in:       in,
		out:      out,
		errOut:   errOut,
		dry:      dry,
		getenv:   getenv,
		isTTY:    tty,
		lookPath: h.LookPath,
		readFile: os.ReadFile,
		numCPU:   h.NumCPU,
		ui:       u,
		prompter: prompter,
		runner:   runner,
		http:     httpClient,
		state:    st,
		creds:    creds,
		stack:    stk,
	}
	if h.onOpen != nil {
		h.onOpen(e)
	}
	return e, nil
}

// isUTF8Locale reports whether the highest-precedence non-empty locale
// environment variable (LC_ALL, LC_CTYPE, LANG) specifies a UTF-8 encoding.
func isUTF8Locale(getenv func(string) string) bool {
	if getenv == nil {
		return false
	}
	for _, k := range []string{"LC_ALL", "LC_CTYPE", "LANG"} {
		if v := getenv(k); v != "" {
			lv := strings.ToLower(v)
			return strings.Contains(lv, "utf-8") || strings.Contains(lv, "utf8")
		}
	}
	return false
}

func cmdCtx(cmd *cobra.Command) context.Context {
	if cmd != nil && cmd.Context() != nil {
		return cmd.Context()
	}
	return context.Background()
}

// migrateIfNeeded runs legacy bash-to-Go server migration when running as root
// (or against a test root).
func migrateIfNeeded(ctx context.Context, h Host, root string, creds *secrets.Store, errOut io.Writer, dry bool) error {
	if sys.NewRoot(root).IsHost() && h.Geteuid() != 0 {
		return nil
	}
	migUI := ui.New(ui.Options{
		Out:    errOut,
		Err:    errOut,
		TTY:    h.IsTTY(errOut),
		DryRun: dry,
		Runner: h.Runner,
	})
	_, err := update.MigrateServer(ctx, update.MigrateOptions{
		Root:   root,
		Creds:  creds,
		Runner: h.Runner,
		UI:     migUI,
		DryRun: dry,
	})
	if err == nil && !dry && sys.NewRoot(root).IsHost() {
		checkCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		if scheduleErr := packages.EnsureSchedule(checkCtx, root, h.Runner); scheduleErr != nil {
			migUI.Warn("Could not schedule LEMP package checks: %v", scheduleErr)
		}
	}
	return err
}

// openCredsStore opens the encrypted credentials store.
func openCredsStore(root string) *secrets.Store {
	r := sys.NewRoot(root)
	encPath := r.Path(strings.TrimPrefix(secrets.DefaultStorePath, "/"))
	keyPath := r.Path(strings.TrimPrefix(secrets.DefaultKeyPath, "/"))
	plainPath := r.Path(strings.TrimPrefix(secrets.DefaultPlaintextPath, "/"))
	return &secrets.Store{
		Path:          encPath,
		Sealer:        &secrets.Sealer{Path: keyPath},
		PlaintextPath: plainPath,
	}
}

// cliRun wraps a command handler with h.openEnv(cmd, true).
func cliRun(h Host, f func(e *cliEnv, args []string) error) func(*cobra.Command, []string) error {
	return cliRunWithOptions(h, true, false, f)
}

// cliRunQuiet wraps a root-required command handler with UI stdout suppressed
// so structured output on stdout stays clean.
func cliRunQuiet(h Host, f func(e *cliEnv, args []string) error) func(*cobra.Command, []string) error {
	return cliRunWithOptions(h, true, true, f)
}

// cliRunOptionalRoot wraps a command handler with h.openEnv(cmd, false).
func cliRunOptionalRoot(h Host, f func(e *cliEnv, args []string) error) func(*cobra.Command, []string) error {
	return cliRunWithOptions(h, false, false, f)
}

func cliRunWithOptions(h Host, needRoot, quietUI bool, f func(e *cliEnv, args []string) error) func(*cobra.Command, []string) error {
	return func(cmd *cobra.Command, args []string) error {
		e, err := h.openEnv(cmd, needRoot, quietUI)
		if err != nil {
			return err
		}
		if e.ctx == nil {
			e.ctx = cmdCtx(cmd)
		}
		return f(e, args)
	}
}

// flagOrEnv returns the value with precedence: explicit CLI flag > MEOW_* env > def.
func flagOrEnv(cmd *cobra.Command, flagName, envName, def string, getenv func(string) string) string {
	if cmd != nil && flagName != "" && cmd.Flags().Changed(flagName) {
		if v, err := cmd.Flags().GetString(flagName); err == nil {
			return v
		}
	}
	if envName != "" && getenv != nil {
		if v := getenv(envName); v != "" {
			return v
		}
	}
	return def
}

func (e *cliEnv) freshChecker(d distro.Distro) stack.FreshChecker {
	var pkg stack.FreshPackages
	if d != nil {
		pkg = d
	}
	return stack.FreshChecker{
		Distro: pkg,
		Svc:    e.stack.Svc,
		State:  e.state,
		Runner: e.runner,
		Root:   e.root,
	}
}

func (e *cliEnv) loadInstalled() (*state.Env, error) {
	if err := e.freshChecker(nil).RequireInstalled(); err != nil {
		return nil, err
	}
	if _, err := e.stack.EnsureDistro(); err != nil {
		return nil, err
	}
	return e.stack.LoadEnv()
}

func getenvInt(getenv func(string) string, name string) int {
	if getenv == nil {
		return 0
	}
	s := strings.TrimSpace(getenv(name))
	if s == "" {
		return 0
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		return 0
	}
	return n
}

func formatKVError(arg string) error {
	return fmt.Errorf("invalid setting %q: expected KEY=VALUE", arg)
}
