package stack

import (
	"context"
	"fmt"
	"strings"

	"meow/internal/core/stack/db"
	"meow/internal/core/stack/nginx"
	"meow/internal/core/state"
	"meow/internal/core/sys"
)

// InstallPlan describes the non-interactive selections for a fresh stack install.
type InstallPlan struct {
	DBEngine   string
	DBVersion  string
	PHPVersion string
	TuneRole   string
	Dry        bool
}

// InstallResult summarizes the installed stack components.
type InstallResult struct {
	NginxVersion string
	DBEngine     string
	DBVersion    string
	DBService    string
	PHPVersion   string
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
	if err := (nginx.Installer{D: d, S: s.Svc, UI: s.opts.UI, State: s.opts.State}).Install(ctx); err != nil {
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

	s.step("Installing PHP " + plan.PHPVersion)
	if err := s.PHPInstaller().Install(ctx, plan.PHPVersion); err != nil {
		return InstallResult{}, err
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
		PHP:       []state.PHP{s.phpEntry(plan.PHPVersion)},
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
	if err := s.opts.State.WriteInstalled(plan.Dry); err != nil {
		return InstallResult{}, err
	}

	return InstallResult{
		NginxVersion: s.nginxVersion(ctx),
		DBEngine:     dbEngine,
		DBVersion:    plan.DBVersion,
		DBService:    dbService,
		PHPVersion:   plan.PHPVersion,
	}, nil
}

func (s *Stack) nginxVersion(ctx context.Context) string {
	res, err := s.opts.Runner.Run(ctx, sys.Cmd{Name: "nginx", Args: []string{"-v"}})
	if err != nil {
		return ""
	}
	out := strings.TrimSpace(string(res.Stderr))
	if out == "" {
		out = strings.TrimSpace(string(res.Stdout))
	}
	if _, ver, ok := strings.Cut(out, "nginx/"); ok {
		return strings.TrimSpace(ver)
	}
	return out
}
