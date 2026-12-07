// Package stack assembles the core LEMP stack managers around a shared host
// root, runner, UI, credentials store, and installed environment.
package stack

import (
	"context"
	"fmt"
	"net/http"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"meow/internal/core/distro"
	"meow/internal/core/secrets"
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
	"meow/internal/core/txn"
	"meow/internal/core/ui"
	"meow/internal/core/versions"
)

// Options configures a Stack assembler.
type Options struct {
	Root      string
	Runner    sys.Runner
	UI        *ui.UI
	Prompter  *ui.Prompter
	HTTP      *http.Client
	State     state.Store
	Creds     *secrets.Store
	LookPath  func(string) (string, error)
	Getenv    func(string) string
	NumCPU    func() int
	DryRun    bool
	OwnedFile string // optional override for db.OwnedFile when Root == ""

	// Optional configuration overrides (typically from CLI environment).
	PMAVersion   string
	ACMEStaging  bool
	SSLEmail     string
	Yes          bool
	PanelURL     string
	RefreshCache bool
}

// Stack assembles and caches the core LEMP stack managers.
type Stack struct {
	opts Options

	Info   sys.OSInfo
	Distro distro.Distro
	Env    *state.Env
	Svc    svc.Manager
	Layout nginx.Layout
	DB     *db.Server
}

// New creates a Stack with defaults filled for omitted collaborators.
func New(opts Options) *Stack {
	if opts.Runner == nil {
		opts.Runner = sys.Exec{}
	}
	if opts.HTTP == nil {
		opts.HTTP = &http.Client{Timeout: 30 * time.Second}
	}
	if opts.LookPath == nil {
		opts.LookPath = exec.LookPath
	}
	if opts.State.Root == "" && opts.Root != "" {
		opts.State.Root = opts.Root
	}
	return &Stack{
		opts:   opts,
		Svc:    svc.Manager{UI: opts.UI, Runner: opts.Runner},
		Layout: nginx.At(opts.Root),
	}
}

// EnsureDistro detects the host OS and initializes Distro if not already done.
func (s *Stack) EnsureDistro() (distro.Distro, error) {
	if s.Distro != nil {
		return s.Distro, nil
	}
	info, err := sys.DetectOS(s.opts.Root, s.opts.Runner)
	if err != nil {
		return nil, err
	}
	d, err := distro.New(distro.Options{
		Info:   info,
		Root:   s.opts.Root,
		Runner: s.opts.Runner,
		UI:     s.opts.UI,
	})
	if err != nil {
		return nil, err
	}
	s.Info = info
	s.Distro = d
	return d, nil
}

// BuildDBServer constructs a *db.Server for env without mutating s.DB.
func (s *Stack) BuildDBServer(env *state.Env) (*db.Server, error) {
	ownedPath := filepath.Join(s.opts.Root, db.OwnedFile)
	if s.opts.Root == "" && s.opts.OwnedFile != "" {
		ownedPath = s.opts.OwnedFile
	}
	ledger, err := db.NewLedger(ownedPath)
	if err != nil {
		return nil, err
	}
	srv := &db.Server{
		Engine:  env.DB.Engine,
		Service: env.DB.Service,
		Runner:  s.opts.Runner,
		UI:      s.opts.UI,
		Creds:   s.opts.Creds,
		Ledger:  ledger,
	}
	if s.opts.DryRun && ledger != nil {
		srv.Ledger = db.NewDryLedger(ledger)
	}
	if env.DB.DefaultsFile != "" {
		srv.Args = []string{
			"--defaults-extra-file=" + env.DB.DefaultsFile,
			"--batch", "--skip-column-names", "--default-character-set=utf8mb4",
		}
	}
	return srv, nil
}

// InitDB initializes s.DB from env if a database engine is configured.
func (s *Stack) InitDB(env *state.Env) error {
	if env == nil || env.DB.Engine == "" {
		s.DB = nil
		return nil
	}
	srv, err := s.BuildDBServer(env)
	if err != nil {
		return err
	}
	s.DB = srv
	return nil
}

// LoadEnv loads env.json into s.Env and initializes s.DB when a DB engine is present.
func (s *Stack) LoadEnv() (*state.Env, error) {
	env, err := s.opts.State.LoadEnv()
	if err != nil {
		return nil, err
	}
	s.Env = env
	if err := s.InitDB(env); err != nil {
		return nil, err
	}
	return env, nil
}

// LoadAll ensures OS/distro detection and loads env.json + DB server.
func (s *Stack) LoadAll() (*state.Env, error) {
	if _, err := s.EnsureDistro(); err != nil {
		return nil, err
	}
	return s.LoadEnv()
}

// DefaultPHP returns the primary installed PHP version, or "".
func (s *Stack) DefaultPHP() string {
	if s.Env != nil && len(s.Env.PHP) > 0 {
		return s.Env.PHP[0].Ver
	}
	return ""
}

// PHPInfo returns the state.PHP entry for ver, or a zero state.PHP if not installed.
func (s *Stack) PHPInfo(ver string) state.PHP {
	if s.Env == nil {
		return state.PHP{}
	}
	for _, p := range s.Env.PHP {
		if p.Ver == ver {
			return p
		}
	}
	return state.PHP{}
}

// HasPHP reports whether ver is in the installed PHP list.
func (s *Stack) HasPHP(ver string) bool {
	return ver != "" && s.PHPInfo(ver).Ver == ver
}

// PHPVersions returns the list of installed PHP version strings in env.json order.
func (s *Stack) PHPVersions() []string {
	if s.Env == nil || len(s.Env.PHP) == 0 {
		return nil
	}
	vers := make([]string, len(s.Env.PHP))
	for i, p := range s.Env.PHP {
		vers[i] = p.Ver
	}
	return vers
}

// PHPInstaller returns a PHP-FPM installer.
func (s *Stack) PHPInstaller() php.Installer {
	return php.Installer{D: s.Distro, S: s.Svc, UI: s.opts.UI, Ini: s.PHPIni(), Root: s.opts.Root}
}

// Txn returns a transaction manager for nginx config edits.
func (s *Stack) Txn() *txn.Txn {
	return txn.New(s.opts.Runner, s.opts.UI, s.Distro, s.Svc)
}

// PHPIni returns a PHP ini editor.
func (s *Stack) PHPIni() php.Ini {
	return php.Ini{D: s.Distro, Root: s.opts.Root}
}

// PHPCfg returns a PHP configuration manager.
func (s *Stack) PHPCfg() php.Cfg {
	return php.Cfg{Ini: s.PHPIni(), Layout: s.Layout, Txn: s.Txn()}
}

// Login returns a basic-auth login manager.
func (s *Stack) Login() *login.Manager {
	return &login.Manager{Layout: s.Layout, Store: s.opts.Creds}
}

// PMA returns a phpMyAdmin manager.
func (s *Stack) PMA() *pma.Manager {
	return &pma.Manager{
		Root:       s.opts.Root,
		Version:    s.opts.PMAVersion,
		HTTP:       s.opts.HTTP,
		Runner:     s.opts.Runner,
		UI:         s.opts.UI,
		Prompter:   s.opts.Prompter,
		Distro:     s.Distro,
		Layout:     s.Layout,
		Vhosts:     site.In(s.Layout),
		Txn:        s.Txn(),
		Login:      s.Login(),
		DefaultPHP: s.DefaultPHP(),
	}
}

// Composer returns a Composer manager.
func (s *Stack) Composer() *composer.Manager {
	return &composer.Manager{
		Root:       s.opts.Root,
		HTTP:       s.opts.HTTP,
		Runner:     s.opts.Runner,
		UI:         s.opts.UI,
		Distro:     s.Distro,
		DefaultPHP: s.DefaultPHP(),
		LookPath:   s.opts.LookPath,
	}
}

// Certbot returns a Let's Encrypt certbot manager.
func (s *Stack) Certbot() *certbot.Manager {
	return &certbot.Manager{
		Runner:   s.opts.Runner,
		UI:       s.opts.UI,
		Prompter: s.opts.Prompter,
		HTTP:     s.opts.HTTP,
		LookPath: s.opts.LookPath,
		Distro:   s.Distro,
		Layout:   s.Layout,
		State:    s.opts.State,
		Svc:      s.Svc,
		Staging:  s.opts.ACMEStaging,
		Email:    s.opts.SSLEmail,
		Yes:      s.opts.Yes,
		Root:     s.opts.Root,
	}
}

// Site returns a site manager.
func (s *Stack) Site() *site.Manager {
	var envVal state.Env
	if s.Env != nil {
		envVal = *s.Env
	}
	var dbProv site.DBProvisioner
	var dbOwned db.Ownership
	creds := s.opts.Creds
	if s.DB != nil {
		dbProv = s.DB
		if s.DB.Ledger != nil {
			dbOwned = s.DB.Ledger
		}
		if creds == nil && s.DB.Creds != nil {
			creds = s.DB.Creds
		}
	}
	return &site.Manager{
		Runner:  s.opts.Runner,
		UI:      s.opts.UI,
		Distro:  s.Distro,
		Layout:  s.Layout,
		State:   s.opts.State,
		Txn:     s.Txn(),
		Env:     envVal,
		PHPCfg:  s.PHPCfg(),
		DB:      dbProv,
		DBOwned: dbOwned,
		Creds:   creds,
		PMA:     s.PMA(),
	}
}

// WP returns a WordPress manager.
func (s *Stack) WP() *wp.Manager {
	return &wp.Manager{
		Root:     s.opts.Root,
		HTTP:     s.opts.HTTP,
		Runner:   s.opts.Runner,
		UI:       s.opts.UI,
		Prompter: s.opts.Prompter,
		Distro:   s.Distro,
		Store:    s.opts.Creds,
		Sites:    s.Site(),
		Getenv:   s.opts.Getenv,
	}
}

// Laravel returns a Laravel manager.
func (s *Stack) Laravel() *laravel.Manager {
	dbEngine := ""
	if s.Env != nil {
		dbEngine = s.Env.DB.Engine
	}
	return &laravel.Manager{
		Root:     s.opts.Root,
		Runner:   s.opts.Runner,
		UI:       s.opts.UI,
		Prompter: s.opts.Prompter,
		Distro:   s.Distro,
		Composer: s.Composer(),
		Sites:    s.Site(),
		DBEngine: dbEngine,
	}
}

// Panel returns a lemp-panel manager.
func (s *Stack) Panel() *panel.Manager {
	credsPath := ""
	if s.opts.Creds != nil {
		credsPath = s.opts.Creds.Path
	}
	return &panel.Manager{
		PanelURL:  s.opts.PanelURL,
		Arch:      s.Info.Arch,
		Runner:    s.opts.Runner,
		UI:        s.opts.UI,
		Prompter:  s.opts.Prompter,
		HTTP:      s.opts.HTTP,
		Distro:    s.Distro,
		Layout:    s.Layout,
		Vhosts:    site.In(s.Layout),
		Txn:       s.Txn(),
		Svc:       s.Svc,
		Login:     s.Login(),
		Certbot:   s.Certbot(),
		State:     s.opts.State,
		CredsPath: credsPath,
	}
}

// VersionsFinder returns an upstream version finder.
func (s *Stack) VersionsFinder(refresh bool) *versions.Finder {
	return &versions.Finder{
		HTTP:     s.opts.HTTP,
		Distro:   s.Distro,
		UI:       s.opts.UI,
		CacheDir: filepath.Join(s.opts.Root, "var/cache/meow-lemp"),
		Now:      time.Now,
		Refresh:  refresh || s.opts.RefreshCache,
	}
}

// TuneApplier returns a tune.Applier for the current stack.
func (s *Stack) TuneApplier() tune.Applier {
	var phpVers []string
	if s.Env != nil {
		for _, p := range s.Env.PHP {
			phpVers = append(phpVers, p.Ver)
		}
	}
	return tune.Applier{
		D:           s.Distro,
		Server:      s.DB,
		PHPVersions: phpVers,
		Ini:         s.PHPIni(),
		Layout:      s.Layout,
		Txn:         s.Txn(),
		UI:          s.opts.UI,
		Runner:      s.opts.Runner,
		Root:        s.opts.Root,
	}
}

func (s *Stack) statusDeps() StatusDeps {
	var env state.Env
	if s.Env != nil {
		env = *s.Env
	}
	return StatusDeps{
		UI:     s.opts.UI,
		Runner: s.opts.Runner,
		Info:   s.Info,
		Env:    env,
		Distro: s.Distro,
		Sites:  s.Site(),
		PMAInstalled: func() bool {
			return s.PMA().Installed()
		},
		PanelDomain: func() (string, error) {
			return s.Panel().Domain()
		},
		CertbotInstalled: func() bool {
			_, err := s.opts.LookPath("certbot")
			return err == nil
		},
	}
}

// CollectStatus gathers the system, service, site, and extras status report.
func (s *Stack) CollectStatus(ctx context.Context) (*StatusReport, error) {
	return CollectStatus(ctx, s.statusDeps())
}

// Status prints the system, service, site, and extras status report.
func (s *Stack) Status(ctx context.Context) error {
	return ShowStatus(ctx, s.statusDeps())
}

// TuneOptions configures RAM/CPU detection and overrides for TunePlan.
type TuneOptions struct {
	Role     string
	RAMMB    int
	CPUs     int
	AvgMB    int
	ReadFile func(string) ([]byte, error) // defaults to reading under s.opts.Root
	NumCPU   func() int                   // defaults to runtime.NumCPU
}

// TunePlan detects host RAM/CPU and computes the sizing plan for the current stack.
func (s *Stack) TunePlan(opts TuneOptions) (tune.Inputs, tune.Plan) {
	ramMBOverride := opts.RAMMB
	if ramMBOverride == 0 {
		ramMBOverride = getenvInt(s.opts.Getenv, "MEOW_RAM_MB")
	}
	cpusOverride := opts.CPUs
	if cpusOverride == 0 {
		cpusOverride = getenvInt(s.opts.Getenv, "MEOW_CPUS")
	}
	avgMB := opts.AvgMB
	if avgMB <= 0 {
		avgMB = getenvInt(s.opts.Getenv, "MEOW_AVG_MB")
	}
	if avgMB <= 0 {
		avgMB = 64
	}
	readFile := opts.ReadFile
	if readFile == nil {
		readFile = sys.NewRoot(s.opts.Root).ReadFile
	}
	numCPU := opts.NumCPU
	if numCPU == nil {
		numCPU = s.opts.NumCPU
	}
	if numCPU == nil {
		numCPU = runtime.NumCPU
	}
	ramMB, cpus := tune.Detect(readFile, numCPU, ramMBOverride, cpusOverride)
	haveDB := s.Env != nil && s.Env.DB.Engine != ""
	role := opts.Role
	if role == "" {
		if haveDB {
			role = "shared"
		} else {
			role = "web"
		}
	}
	engine := ""
	if s.Env != nil {
		engine = s.Env.DB.Engine
	}
	in := tune.Inputs{
		RAMMB:   ramMB,
		CPUs:    cpus,
		Role:    role,
		AvgMB:   avgMB,
		HavePHP: s.Env != nil && len(s.Env.PHP) > 0,
		HaveDB:  haveDB,
		Engine:  engine,
	}
	return in, tune.Calc(in)
}

// TuneAll computes the tuning plan for opts and applies it to DB, PHP-FPM, and nginx.
func (s *Stack) TuneAll(ctx context.Context, opts TuneOptions) error {
	in, plan := s.TunePlan(opts)
	return s.TuneApplier().All(ctx, in, plan)
}

// TunePHP computes the tuning plan for opts and applies it to PHP-FPM only.
func (s *Stack) TunePHP(ctx context.Context, opts TuneOptions) error {
	in, plan := s.TunePlan(opts)
	return s.TuneApplier().PHP(ctx, in, plan)
}

// PHPShow returns the effective PHP settings for ver, defaulting to the primary
// installed PHP version when ver is empty.
func (s *Stack) PHPShow(ver string) ([]php.KV, error) {
	if ver == "" {
		ver = s.DefaultPHP()
	}
	if ver == "" {
		return nil, fmt.Errorf("no PHP version installed")
	}
	return s.PHPCfg().Show(ver), nil
}

var _ ExtrasTarget = (*Stack)(nil)

// InstallPMA installs phpMyAdmin.
func (s *Stack) InstallPMA(ctx context.Context) error {
	return s.PMA().Install(ctx)
}

// InstallComposer installs Composer using phpVer.
func (s *Stack) InstallComposer(ctx context.Context, phpVer string) error {
	return s.Composer().Install(ctx, phpVer)
}

// InstallCertbot installs Certbot via the host distro.
func (s *Stack) InstallCertbot(ctx context.Context) error {
	return s.Distro.CertbotInstall(ctx)
}

// InstallWP installs WordPress for domain using phpVer.
func (s *Stack) InstallWP(ctx context.Context, domain, phpVer string) error {
	_, err := s.WP().Install(ctx, site.AddOptions{Domain: domain, PHP: phpVer})
	return err
}

// InstallLaravel creates a new Laravel site for domain using phpVer.
func (s *Stack) InstallLaravel(ctx context.Context, domain, phpVer string) error {
	_, err := s.Laravel().New(ctx, site.AddOptions{Domain: domain, PHP: phpVer})
	return err
}

// InstallPanel installs lemp-panel for domain.
func (s *Stack) InstallPanel(ctx context.Context, domain string) error {
	return s.Panel().Install(ctx, panel.InstallOptions{Domain: domain})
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
