package stack

import (
	"context"
	"fmt"
	"strings"

	"meow/internal/core/applog"
	"meow/internal/core/stack/db"
	"meow/internal/core/stack/nginx"
	"meow/internal/core/state"
	"meow/internal/core/sys"
)

// InstallPlan describes the non-interactive selections for a fresh stack install.
type InstallPlan struct {
	NginxTrack  string
	DBEngine    string
	DBVersion   string
	PHPVersion  string
	PHPVersions []string
	TuneRole    string
	Dry         bool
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

// Install performs a non-interactive fresh LEMP stack installation according to plan.
func (s *Stack) Install(ctx context.Context, plan InstallPlan) (InstallResult, error) {
	d, err := s.EnsureDistro()
	if err != nil {
		return InstallResult{}, err
	}

	s.step("Preparing the system")
	if err := d.Base(ctx); err != nil {
		return InstallResult{}, err
	}
	if _, err := s.opts.LookPath("jq"); err != nil {
		if err := d.PkgInstall(ctx, "Installing jq", "jq"); err != nil {
			return InstallResult{}, err
		}
	}

	s.step("Installing nginx")
	if err := (nginx.Installer{D: d, S: s.Svc, UI: s.opts.UI, State: s.opts.State, Track: plan.NginxTrack}).Install(ctx); err != nil {
		return InstallResult{}, err
	}

	s.step("Installing the database")
	dbEngine := plan.DBEngine
	var dbService string
	switch dbEngine {
	case "mariadb":
		srv, err := (db.Installer{D: d, S: s.Svc, UI: s.opts.UI, Runner: s.opts.Runner, Creds: s.opts.Creds}).InstallMariaDB(ctx, plan.DBVersion)
		if err != nil {
			return InstallResult{}, err
		}
		dbService = srv.Service
		s.DB = &srv
	case "mysql":
		srv, err := (db.Installer{D: d, S: s.Svc, UI: s.opts.UI, Runner: s.opts.Runner, Creds: s.opts.Creds}).InstallMySQL(ctx, plan.DBVersion)
		if err != nil {
			return InstallResult{}, err
		}
		dbService = srv.Service
		s.DB = &srv
	default:
		dbEngine = ""
		s.info("No database selected")
	}

	phpVers := dedupStrings(plan.PHPVersions)
	if len(phpVers) == 0 && plan.PHPVersion != "" {
		phpVers = []string{plan.PHPVersion}
	}
	primaryPHP := plan.PHPVersion
	if primaryPHP == "" && len(phpVers) > 0 {
		primaryPHP = phpVers[0]
	}

	s.step("Installing PHP " + strings.Join(phpVers, ", "))
	phpEntries := make([]state.PHP, 0, len(phpVers))
	for _, ver := range phpVers {
		if err := s.PHPInstaller().Install(ctx, ver); err != nil {
			return InstallResult{}, err
		}
		phpEntries = append(phpEntries, s.phpEntry(ver))
	}
	if err := d.SELinux(ctx, s.opts.State.SitesRoot()); err != nil {
		return InstallResult{}, err
	}

	envIn := state.EnvInput{
		Family:    s.Info.Family,
		OSID:      s.Info.ID,
		OSVersion: s.Info.Version,
		NginxDir:  s.Layout.Dir,
		WebUser:   nginx.WebUser,
		DBEngine:  dbEngine,
		DBService: dbService,
		PHP:       phpEntries,
	}
	if !plan.Dry {
		if err := s.opts.State.WriteEnv(envIn); err != nil {
			return InstallResult{}, err
		}
		loaded, err := s.opts.State.LoadEnv()
		if err != nil {
			return InstallResult{}, err
		}
		s.Env = loaded
	} else {
		s.Env = &state.Env{
			Family:       s.Info.Family,
			OS:           s.Info.ID + " " + s.Info.Version,
			NginxConfDir: s.Layout.Dir,
			SitesRoot:    s.opts.State.SitesRoot(),
			WebUser:      nginx.WebUser,
			PHP:          envIn.PHP,
			DB:           state.DB{Engine: dbEngine, Service: dbService},
		}
	}

	s.step("Tuning for this server")
	if s.opts.UI != nil {
		s.opts.UI.Title("Tuning")
	}
	if err := s.TuneAll(ctx, TuneOptions{Role: plan.TuneRole}); err != nil {
		return InstallResult{}, err
	}
	active, _, _ := d.FirewallStatus(ctx)
	if err := s.configureFail2ban(ctx, DetectSSHPort(s.opts.Root, ctx, s.opts.Runner), plan.Dry, active); err != nil {
		return InstallResult{}, fmt.Errorf("configuring Fail2Ban: %w", err)
	}
	if !plan.Dry && !s.opts.DryRun {
		if err := applog.InstallRetention(s.opts.Root); err != nil {
			return InstallResult{}, err
		}
	}
	if err := s.opts.State.WriteInstalled(plan.Dry); err != nil {
		return InstallResult{}, err
	}

	return InstallResult{
		NginxVersion: NginxVersion(ctx, s.opts.Runner),
		DBEngine:     dbEngine,
		DBVersion:    plan.DBVersion,
		DBService:    dbService,
		PHPVersion:   primaryPHP,
		PHPVersions:  phpVers,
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
