package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"meow/internal/core/distro"
	"meow/internal/core/fresh"
	"meow/internal/core/osinfo"
	"meow/internal/core/prompt"
	"meow/internal/core/secrets"
	"meow/internal/core/stack"
	"meow/internal/core/stack/certbot"
	"meow/internal/core/stack/composer"
	"meow/internal/core/stack/db"
	"meow/internal/core/stack/laravel"
	"meow/internal/core/stack/login"
	"meow/internal/core/stack/nginx"
	"meow/internal/core/stack/panel"
	"meow/internal/core/stack/php"
	"meow/internal/core/stack/pma"
	"meow/internal/core/stack/site"
	"meow/internal/core/stack/wp"
	"meow/internal/core/state"
	"meow/internal/core/svc"
	"meow/internal/core/sys"
	"meow/internal/core/tune"
	"meow/internal/core/ui"
	"meow/internal/core/update"
	"meow/internal/core/versions"
)

// geteuid and isStdoutTTY are seams overridden in tests.
var (
	geteuid     = os.Geteuid
	isStdoutTTY = func(w io.Writer) bool {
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
)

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
	prompter *prompt.Prompter
	runner   sys.Runner
	http     *http.Client
	state    state.Store
	creds    *secrets.Store
	svc      svc.Manager

	// Lazily populated by ensureDistro / loadInstalled.
	info   osinfo.Info
	distro distro.Distro
	env    *state.Env
	dbSrv  *db.Server
	stack  *stack.Stack
}

// openEnv is the seam between commands and the host machine. Tests replace it
// to inject fake runners, temp roots, and custom env/TTY predicates.
var openEnv = func(cmd *cobra.Command, needRoot bool) (*cliEnv, error) {
	if needRoot && geteuid() != 0 {
		return nil, errors.New("run as root")
	}
	return newCLIEnv(cmd, "", os.Getenv)
}

func newCLIEnv(cmd *cobra.Command, root string, getenv func(string) string) (*cliEnv, error) {
	return newCLIEnvWithRunner(cmd, root, getenv, nil)
}

func newCLIEnvWithRunner(cmd *cobra.Command, root string, getenv func(string) string, runner sys.Runner) (*cliEnv, error) {
	if getenv == nil {
		getenv = os.Getenv
	}
	dry := getenv("MEOW_DRY_RUN") == "1"
	if cmd != nil && cmd.Flags().Lookup("dry-run") != nil {
		if f, err := cmd.Flags().GetBool("dry-run"); err == nil && f {
			dry = true
		}
	}
	in := cmd.InOrStdin()
	out := cmd.OutOrStdout()
	errOut := cmd.ErrOrStderr()
	if runner == nil {
		runner = sys.Exec{}
	}
	tty := func() bool { return isStdoutTTY(out) }

	logPath := filepath.Join(root, "var/log/meow-lemp.log")
	if root != "" {
		logPath = ""
	}
	u := ui.New(ui.Options{
		Out:      out,
		Err:      errOut,
		LogPath:  logPath,
		DebugDir: filepath.Join(root, "var/log"),
		TTY:      tty(),
		DryRun:   dry,
		Version:  Version,
		Runner:   runner,
	})
	creds := openCredsStore(root)
	if err := migrateIfNeeded(cmdCtx(cmd), root, creds, errOut, runner, dry); err != nil {
		return nil, err
	}
	st := state.Store{
		Root:         root,
		SitesRootEnv: getenv("MEOW_SITES_ROOT"),
		Version:      Version,
	}
	httpClient := &http.Client{Timeout: 30 * time.Second}
	prompter := &prompt.Prompter{UI: u, In: in, Getenv: getenv}
	stk := stack.New(stack.Options{
		Root:         root,
		Runner:       runner,
		UI:           u,
		Prompter:     prompter,
		HTTP:         httpClient,
		State:        st,
		Creds:        creds,
		LookPath:     exec.LookPath,
		Getenv:       getenv,
		DryRun:       dry,
		PMAVersion:   getenv("MEOW_PMA_VERSION"),
		ACMEStaging:  getenv("MEOW_ACME_STAGING") == "1",
		SSLEmail:     getenv("MEOW_SSL_EMAIL"),
		Yes:          getenv("MEOW_YES") == "1",
		PanelURL:     getenv("MEOW_PANEL_URL"),
		RefreshCache: getenv("MEOW_REFRESH") == "1",
	})
	return &cliEnv{
		ctx:      cmdCtx(cmd),
		root:     root,
		in:       in,
		out:      out,
		errOut:   errOut,
		dry:      dry,
		getenv:   getenv,
		isTTY:    tty,
		lookPath: exec.LookPath,
		readFile: os.ReadFile,
		numCPU:   runtime.NumCPU,
		ui:       u,
		prompter: prompter,
		runner:   runner,
		http:     httpClient,
		state:    st,
		creds:    creds,
		svc:      stk.Svc,
		stack:    stk,
	}, nil
}

func cmdCtx(cmd *cobra.Command) context.Context {
	if cmd != nil && cmd.Context() != nil {
		return cmd.Context()
	}
	return context.Background()
}

// migrateIfNeeded runs legacy bash-to-Go server migration when running as root
// (or against a test root).
func migrateIfNeeded(ctx context.Context, root string, creds *secrets.Store, errOut io.Writer, runner sys.Runner, dry bool) error {
	if root == "" && geteuid() != 0 {
		return nil
	}
	migUI := ui.New(ui.Options{
		Out:    errOut,
		Err:    errOut,
		TTY:    isStdoutTTY(errOut),
		DryRun: dry,
		Runner: runner,
	})
	_, err := update.MigrateServer(ctx, update.MigrateOptions{
		Root:   root,
		Creds:  creds,
		Runner: runner,
		UI:     migUI,
		DryRun: dry,
	})
	return err
}

// openCredsStore opens the encrypted credentials store.
func openCredsStore(root string) *secrets.Store {
	encPath := filepath.Join(root, "root/.meow-lemp/credentials.enc")
	keyPath := filepath.Join(root, "etc/meow-lemp/credentials.key")
	plainPath := filepath.Join(root, "root/.meow-lemp/credentials")
	return &secrets.Store{
		Path:          encPath,
		Sealer:        &secrets.Sealer{Path: keyPath},
		PlaintextPath: plainPath,
	}
}

// cliRun wraps a command handler with openEnv(cmd, true).
func cliRun(f func(e *cliEnv, args []string) error) func(*cobra.Command, []string) error {
	return func(cmd *cobra.Command, args []string) error {
		e, err := openEnv(cmd, true)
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

func boolFlagOrEnv(cmd *cobra.Command, flagName, envName string, getenv func(string) string) bool {
	if cmd != nil && flagName != "" && cmd.Flags().Changed(flagName) {
		if v, err := cmd.Flags().GetBool(flagName); err == nil {
			return v
		}
	}
	if envName != "" && getenv != nil {
		return getenv(envName) == "1"
	}
	return false
}

func (e *cliEnv) ensureDistro() (distro.Distro, error) {
	d, err := e.stack.EnsureDistro()
	if err != nil {
		return nil, err
	}
	e.info = e.stack.Info
	e.distro = d
	return d, nil
}

func (e *cliEnv) freshChecker(d distro.Distro) fresh.Checker {
	var pkg fresh.Packages
	if d != nil {
		pkg = d
	}
	return fresh.Checker{
		Distro: pkg,
		Svc:    e.svc,
		State:  e.state,
		Runner: e.runner,
		Root:   e.root,
	}
}

func (e *cliEnv) loadInstalled() (*state.Env, error) {
	if err := e.freshChecker(nil).RequireInstalled(); err != nil {
		return nil, err
	}
	if _, err := e.ensureDistro(); err != nil {
		return nil, err
	}
	env, err := e.stack.LoadEnv()
	if err != nil {
		return nil, err
	}
	e.env = env
	e.dbSrv = e.stack.DB
	return env, nil
}

func (e *cliEnv) setEnv(env *state.Env) {
	e.env = env
	e.stack.Env = env
}

func (e *cliEnv) setDBServer(srv *db.Server) {
	e.dbSrv = srv
	e.stack.DB = srv
}

func (e *cliEnv) layout() nginx.Layout { return e.stack.Layout }

func (e *cliEnv) phpIni() php.Ini { return e.stack.PHPIni() }

func (e *cliEnv) phpCfg() php.Cfg { return e.stack.PHPCfg() }

func (e *cliEnv) defaultPHP() string { return e.stack.DefaultPHP() }

func (e *cliEnv) loginMgr() *login.Manager { return e.stack.Login() }

func (e *cliEnv) pmaMgr() *pma.Manager { return e.stack.PMA() }

func (e *cliEnv) composerMgr() *composer.Manager { return e.stack.Composer() }

func (e *cliEnv) certbotMgr() *certbot.Manager { return e.stack.Certbot() }

func (e *cliEnv) siteMgr() *site.Manager { return e.stack.Site() }

func (e *cliEnv) wpMgr() *wp.Manager { return e.stack.WP() }

func (e *cliEnv) laravelMgr() *laravel.Manager { return e.stack.Laravel() }

func (e *cliEnv) panelMgr() *panel.Manager { return e.stack.Panel() }

func (e *cliEnv) versionsFinder(refresh bool) *versions.Finder {
	return e.stack.VersionsFinder(refresh)
}

func (e *cliEnv) applier() tune.Applier { return e.stack.TuneApplier() }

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
