package stack

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"meow/internal/core/applog"
	"meow/internal/core/stack/db"
	"meow/internal/core/stack/nginx"
	"meow/internal/core/stack/php"
	"meow/internal/core/state"
	"meow/internal/core/sys"
	"meow/internal/core/ui"
)

// InstallPlan describes the non-interactive selections for a fresh stack install.
type InstallPlan struct {
	NginxTrack          string
	DBEngine            string
	DBVersion           string
	PHPVersions         []string // first selected version is primary
	AllowEOLPHPVersions []string // selected versions approved for legacy installation
	TuneRole            string
	UpgradePackages     bool
}

// InstallResult summarizes the installed stack components.
type InstallResult struct {
	NginxVersion string
	DBEngine     string
	DBVersion    string
	DBService    string
	PHPVersion   string
	PHPVersions  []string
}

type installPhase uint8

const (
	prepareSystem installPhase = iota
	installNginx
	installDatabase
	installPHP
	tuneInstall
	configureInstallFail2ban
	installPhaseCount
)

// InstallPhaseCount is the number of core phases in a fresh installation.
const InstallPhaseCount = int(installPhaseCount)

// InstallProgress identifies the core phase that is about to run.
type InstallProgress struct {
	Number int
	Total  int
	Name   string
}

type installProgress struct {
	ui          *ui.UI
	phpVersions []string
	report      func(InstallProgress)
}

const fail2banPhaseName = "Configuring fail2ban"

func (p installProgress) enter(phase installPhase) {
	names := [installPhaseCount]string{
		prepareSystem:            "Preparing the system",
		installNginx:             "Installing nginx",
		installDatabase:          "Installing the database",
		installPHP:               "Installing PHP " + strings.Join(p.phpVersions, ", "),
		tuneInstall:              "Tuning for this server",
		configureInstallFail2ban: fail2banPhaseName,
	}
	name := names[phase]
	if p.report != nil {
		p.report(InstallProgress{Number: int(phase) + 1, Total: InstallPhaseCount, Name: name})
	}
	if p.ui != nil {
		p.ui.Step(name)
	}
}

func (s *Stack) step(msg string) {
	if s.opts.UI != nil {
		s.opts.UI.Step(msg)
	}
}

func (s *Stack) info(format string, args ...any) {
	if s.opts.UI != nil {
		s.opts.UI.Info(format, args...)
	}
}

// PreflightDB checks that no conflicting database service is already running.
func (s *Stack) PreflightDB(ctx context.Context, engine string) error {
	var want string
	switch engine {
	case "mariadb":
		want = "mariadb"
	case "mysql":
		d, err := s.EnsureDistro()
		if err != nil {
			return err
		}
		want = d.MySQLService()
	default:
		return nil
	}
	for _, svcName := range []string{"mariadb", "mysql", "mysqld"} {
		if !s.Svc.Active(ctx, svcName) {
			continue
		}
		realName := svcName
		if res, err := s.opts.Runner.Run(ctx, sys.Cmd{Name: "systemctl", Args: []string{"show", "-p", "Id", "--value", svcName}}); err == nil {
			if id := strings.TrimSpace(string(res.Stdout)); id != "" {
				realName = strings.TrimSuffix(id, ".service")
			}
		}
		if realName == want {
			continue
		}
		return fmt.Errorf("a different database server is already running (%s); remove it first or choose 'none'", realName)
	}
	return nil
}

// Install performs a non-interactive LEMP installation on a host whose
// freshness the caller has verified.
func (s *Stack) Install(ctx context.Context, plan InstallPlan) (InstallResult, error) {
	return s.install(ctx, plan, false, nil)
}

// CheckInstallFresh checks whether the host can start a new install without
// writing state. A verified checkpoint is reported as an InstallInterruptedError.
func (s *Stack) CheckInstallFresh(ctx context.Context) error {
	if _, err := s.EnsureDistro(); err != nil {
		return err
	}
	checker := FreshChecker{
		Distro: s.Distro, Svc: s.Svc, State: s.opts.State, Runner: s.opts.Runner, Root: s.opts.Root,
	}
	return s.withInstallRecovery(checker.Check(ctx))
}

// InstallFresh checks freshness under the install lock before changing the host.
func (s *Stack) InstallFresh(ctx context.Context, plan InstallPlan) (InstallResult, error) {
	return s.InstallFreshWithProgress(ctx, plan, nil)
}

// InstallFreshWithProgress runs a fresh install and reports each core phase
// synchronously before running it. A nil reporter preserves plain output.
func (s *Stack) InstallFreshWithProgress(ctx context.Context, plan InstallPlan, report func(InstallProgress)) (InstallResult, error) {
	return s.install(ctx, plan, true, report)
}

func (s *Stack) installDryRun() (bool, error) {
	// The UI controls preview behavior in the package and service installers.
	dry := s.opts.UI != nil && s.opts.UI.DryRun()
	if s.opts.DryRun && !dry {
		return false, fmt.Errorf("installing in dry-run mode requires a dry-run UI")
	}
	return dry, nil
}

func (s *Stack) install(ctx context.Context, plan InstallPlan, checkFresh bool, report func(InstallProgress)) (InstallResult, error) {
	dry, err := s.installDryRun()
	if err != nil {
		return InstallResult{}, err
	}
	plan.PHPVersions = dedupStrings(plan.PHPVersions)
	for _, version := range plan.PHPVersions {
		if !php.ValidVersion(version) {
			return InstallResult{}, fmt.Errorf("invalid PHP version %q (expected like 8.3)", version)
		}
	}
	if _, err := s.EnsureDistro(); err != nil {
		return InstallResult{}, fmt.Errorf("detecting the host OS: %w", err)
	}

	if !dry {
		unlock, err := s.opts.State.LockInstall()
		if err != nil {
			return InstallResult{}, fmt.Errorf("locking stack installation: %w", err)
		}
		defer unlock()
	}
	if checkFresh {
		if err := s.CheckInstallFresh(ctx); err != nil {
			return InstallResult{}, err
		}
	}

	if len(plan.PHPVersions) != 0 {
		finder := s.VersionsFinder(false)
		for _, version := range plan.PHPVersions {
			if err := finder.ValidatePHPInstall(ctx, version, slices.Contains(plan.AllowEOLPHPVersions, version)); err != nil {
				return InstallResult{}, err
			}
		}
	}

	progress := installProgress{ui: s.opts.UI, phpVersions: plan.PHPVersions, report: report}
	envIn, err := s.provisionInstall(ctx, plan, progress)
	if err != nil {
		return InstallResult{}, err
	}
	if err := s.publishInstallEnv(envIn, plan, dry); err != nil {
		return InstallResult{}, s.withInstallRecovery(err)
	}
	res, err := s.finishInstall(ctx, plan, dry, progress)
	if !dry {
		err = s.withInstallRecovery(err)
	}
	return res, err
}

func (s *Stack) provisionInstall(ctx context.Context, plan InstallPlan, progress installProgress) (state.EnvInput, error) {
	d := s.Distro
	progress.enter(prepareSystem)
	if plan.UpgradePackages {
		if err := d.PkgUpgrade(ctx); err != nil {
			return state.EnvInput{}, fmt.Errorf("upgrading installed OS packages: %w", err)
		}
	}
	if err := d.Base(ctx); err != nil {
		return state.EnvInput{}, fmt.Errorf("preparing the system: %w", err)
	}
	if _, err := s.opts.LookPath("jq"); err != nil {
		if err := d.PkgInstall(ctx, "Installing jq", "jq"); err != nil {
			return state.EnvInput{}, fmt.Errorf("installing jq: %w", err)
		}
	}

	progress.enter(installNginx)
	if err := (nginx.Installer{D: d, S: s.Svc, UI: s.opts.UI, State: s.opts.State, Track: plan.NginxTrack}).Install(ctx); err != nil {
		return state.EnvInput{}, fmt.Errorf("installing nginx: %w", err)
	}

	progress.enter(installDatabase)
	dbEngine := plan.DBEngine
	var dbService string
	switch dbEngine {
	case "mariadb":
		srv, err := (db.Installer{D: d, S: s.Svc, UI: s.opts.UI, Runner: s.opts.Runner, Creds: s.opts.Creds}).InstallMariaDB(ctx, plan.DBVersion)
		if err != nil {
			return state.EnvInput{}, fmt.Errorf("installing MariaDB: %w", err)
		}
		dbService = srv.Service
		s.DB = &srv
	case "mysql":
		srv, err := (db.Installer{D: d, S: s.Svc, UI: s.opts.UI, Runner: s.opts.Runner, Creds: s.opts.Creds}).InstallMySQL(ctx, plan.DBVersion)
		if err != nil {
			return state.EnvInput{}, fmt.Errorf("installing MySQL: %w", err)
		}
		dbService = srv.Service
		s.DB = &srv
	default:
		dbEngine = ""
		s.info("No database selected")
	}

	progress.enter(installPHP)
	phpEntries := make([]state.PHP, 0, len(plan.PHPVersions))
	for _, ver := range plan.PHPVersions {
		if err := s.PHPInstaller().Install(ctx, ver); err != nil {
			return state.EnvInput{}, fmt.Errorf("installing PHP %s: %w", ver, err)
		}
		phpEntries = append(phpEntries, s.phpEntry(ver))
	}
	if err := d.SELinux(ctx, s.opts.State.SitesRoot()); err != nil {
		return state.EnvInput{}, fmt.Errorf("configuring SELinux: %w", err)
	}

	return state.EnvInput{
		Family:    s.Info.Family,
		OSID:      s.Info.ID,
		OSVersion: s.Info.Version,
		NginxDir:  s.Layout.Dir,
		WebUser:   nginx.WebUser,
		DBEngine:  dbEngine,
		DBService: dbService,
		PHP:       phpEntries,
	}, nil
}

func (s *Stack) finishInstall(ctx context.Context, plan InstallPlan, dry bool, progress installProgress) (InstallResult, error) {
	progress.enter(tuneInstall)
	if s.opts.UI != nil {
		s.opts.UI.Title("Tuning")
	}
	if err := s.TuneAll(ctx, TuneOptions{Role: plan.TuneRole}); err != nil {
		return InstallResult{}, fmt.Errorf("tuning the stack: %w", err)
	}
	if !dry {
		if err := s.Isolation().Enable(ctx); err != nil {
			return InstallResult{}, fmt.Errorf("preparing site isolation: %w", err)
		}
	}
	active, _, _ := s.Distro.FirewallStatus(ctx)
	sshPort := DetectSSHPort(s.opts.Root, ctx, s.opts.Runner)
	progress.enter(configureInstallFail2ban)
	if err := s.configureFail2ban(ctx, sshPort, dry, active); err != nil {
		return InstallResult{}, fmt.Errorf("configuring Fail2Ban: %w", err)
	}
	if !dry {
		if err := applog.InstallRetention(s.opts.Root); err != nil {
			return InstallResult{}, fmt.Errorf("installing log retention: %w", err)
		}
		if err := ctx.Err(); err != nil {
			return InstallResult{}, fmt.Errorf("marking the stack installed: %w", err)
		}
		store := s.opts.State
		store.SitesRootEnv = s.Env.SitesRoot
		if err := store.WriteInstalled(false); err != nil {
			return InstallResult{}, fmt.Errorf("marking the stack installed: %w", err)
		}
		// The installed marker wins even if checkpoint cleanup fails.
		if err := store.ClearInstallCheckpoint(); err != nil {
			s.info("Could not remove the install checkpoint: %v", err)
		}
	}

	return InstallResult{
		NginxVersion: NginxVersion(ctx, s.opts.Runner),
		DBEngine:     s.Env.DB.Engine,
		DBVersion:    plan.DBVersion,
		DBService:    s.Env.DB.Service,
		PHPVersion:   s.DefaultPHP(),
		PHPVersions:  plan.PHPVersions,
	}, nil
}

func dedupStrings(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, v := range in {
		if v == "" || seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}
	return out
}
