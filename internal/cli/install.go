package cli

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"meow/internal/core/distro"
	"meow/internal/core/extras"
	"meow/internal/core/prompt"
	"meow/internal/core/stack/db"
	"meow/internal/core/stack/nginx"
	"meow/internal/core/stack/php"
	"meow/internal/core/stack/site"
	"meow/internal/core/state"
	"meow/internal/core/sys"
)

func newInstallCmd(h Host) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "install",
		Short:   "install nginx, a database (MariaDB or MySQL) and PHP-FPM",
		GroupID: groupSetup,
		Args:    cobra.NoArgs,
		RunE:    cliRun(h, func(e *cliEnv, _ []string) error { return e.runInstall() }),
	}
	cmd.Flags().Bool("dry-run", false, "preview changes without modifying the system")
	return cmd
}

func (e *cliEnv) runWelcome() error {
	e.ui.Title("meow " + Version + " is ready")
	if e.getenv("MEOW_YES") != "1" && !e.isTTY() && e.getenv("MEOW_START_INSTALL") == "" {
		e.ui.Info("Next: meow install     (all commands: meow help)")
		return nil
	}
	yes, err := e.prompter.AskYN("START_INSTALL", "Install nginx, a database and PHP on this server now?", true)
	if err != nil {
		return err
	}
	if yes {
		return e.runInstall()
	}
	e.ui.Info("Run 'meow install' when you are ready, or 'meow help' for all commands.")
	return nil
}

func (e *cliEnv) runInstall() error {
	d, err := e.stack.EnsureDistro()
	if err != nil {
		return err
	}
	if err := e.freshChecker(d).Check(e.ctx); err != nil {
		return err
	}
	start := time.Now()
	e.ui.Title(fmt.Sprintf("meow install on %s %s", e.stack.Info.ID, e.stack.Info.Version))

	dbEngine, err := e.prompter.Choose("DB_ENGINE", "Database engine", "mariadb", []prompt.Option{
		{Value: "mariadb", Label: "MariaDB"},
		{Value: "mysql", Label: "MySQL"},
		{Value: "none", Label: "None"},
	})
	if err != nil {
		return err
	}

	finder := e.stack.VersionsFinder(false)
	var dbVer string
	if dbEngine != "none" {
		dbVer, err = finder.Pick(e.ctx, e.prompter, "DB_VERSION", dbEngine, dbEngine+" version", false)
		if err != nil {
			return err
		}
	}
	if err := e.preflightDB(d, dbEngine); err != nil {
		return err
	}

	allowEOL := e.getenv("MEOW_ALLOW_EOL") == "1"
	phpVer, err := finder.Pick(e.ctx, e.prompter, "PHP_VERSION", "php", "PHP version", allowEOL)
	if err != nil {
		return err
	}

	dbLabel := ""
	if dbEngine != "none" {
		dbLabel = dbEngine + " " + dbVer
		e.ui.Info("Plan: nginx + %s + PHP %s", dbLabel, phpVer)
	} else {
		e.ui.Info("Plan: nginx + PHP %s", phpVer)
	}
	e.ui.StepsTotal(6)

	e.ui.Step("Preparing the system")
	if err := d.Base(e.ctx); err != nil {
		return err
	}
	if _, err := e.lookPath("jq"); err != nil {
		if err := d.PkgInstall(e.ctx, "Installing jq", "jq"); err != nil {
			return err
		}
	}

	e.ui.Step("Installing nginx")
	if err := (nginx.Installer{D: d, S: e.stack.Svc, UI: e.ui, State: e.state}).Install(e.ctx); err != nil {
		return err
	}

	e.ui.Step("Installing the database")
	var dbService string
	switch dbEngine {
	case "mariadb":
		srv, err := (db.Installer{D: d, S: e.stack.Svc, UI: e.ui, Runner: e.runner, Creds: e.creds}).InstallMariaDB(e.ctx, dbVer)
		if err != nil {
			return err
		}
		dbService = srv.Service
		e.stack.DB = &srv
	case "mysql":
		srv, err := (db.Installer{D: d, S: e.stack.Svc, UI: e.ui, Runner: e.runner, Creds: e.creds}).InstallMySQL(e.ctx, dbVer)
		if err != nil {
			return err
		}
		dbService = srv.Service
		e.stack.DB = &srv
	default:
		dbEngine = ""
		e.ui.Info("No database selected")
	}

	e.ui.Step("Installing PHP " + phpVer)
	if err := (php.Installer{D: d, S: e.stack.Svc, UI: e.ui, Ini: e.stack.PHPIni(), Root: e.root}).Install(e.ctx, phpVer); err != nil {
		return err
	}
	if err := d.SELinux(e.ctx, e.state.SitesRoot()); err != nil {
		return err
	}

	envIn := state.EnvInput{
		Family:    e.stack.Info.Family,
		OSID:      e.stack.Info.ID,
		OSVersion: e.stack.Info.Version,
		NginxDir:  e.stack.Layout.Dir,
		WebUser:   nginx.WebUser,
		DBEngine:  dbEngine,
		DBService: dbService,
		PHP: []state.PHP{{
			Ver:        phpVer,
			FPMService: d.PHPFPMService(phpVer),
			FPMBin:     d.PHPFPMBin(phpVer),
			PoolDir:    filepath.Dir(d.PHPPoolFile(phpVer)),
			IniDir:     d.PHPIniDir(phpVer),
			SockDir:    filepath.Dir(d.PHPSock(phpVer)),
		}},
	}
	if !e.dry {
		if err := e.state.WriteEnv(envIn); err != nil {
			return err
		}
		if loaded, err := e.state.LoadEnv(); err == nil {
			e.stack.Env = loaded
		}
	} else {
		e.stack.Env = &state.Env{
			Family:       e.stack.Info.Family,
			OS:           e.stack.Info.ID + " " + e.stack.Info.Version,
			NginxConfDir: e.stack.Layout.Dir,
			SitesRoot:    e.state.SitesRoot(),
			WebUser:      nginx.WebUser,
			PHP:          envIn.PHP,
			DB:           state.DB{Engine: dbEngine, Service: dbService},
		}
	}

	e.ui.Step("Tuning for this server")
	if err := e.runTune(false); err != nil {
		return err
	}
	if err := e.state.WriteInstalled(e.dry); err != nil {
		return err
	}

	e.ui.Step("Extras")
	selected, err := extras.Select(e.prompter, e.getenv)
	if err != nil {
		return err
	}
	if len(selected) == 0 {
		e.ui.Info("No extras selected")
	}
	if err := extras.Run(e.ctx, selected, e.extrasHooks(phpVer)); err != nil {
		return err
	}

	e.ui.Summary("meow install finished",
		"nginx", e.nginxVersion(),
		"Database", dbLabel,
		"PHP", phpVer,
		"Duration", time.Since(start).Round(time.Second).String(),
		"Next", "meow site add example.com --db",
		"Status", "meow status",
		"Log", e.ui.LogPath(),
	)
	return nil
}

func (e *cliEnv) preflightDB(d distro.Distro, engine string) error {
	var want string
	switch engine {
	case "mariadb":
		want = "mariadb"
	case "mysql":
		want = d.MySQLService()
	default:
		return nil
	}
	for _, s := range []string{"mariadb", "mysql", "mysqld"} {
		if !e.stack.Svc.Active(e.ctx, s) {
			continue
		}
		realName := s
		if res, err := e.runner.Run(e.ctx, sys.Cmd{Name: "systemctl", Args: []string{"show", "-p", "Id", "--value", s}}); err == nil {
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

func (e *cliEnv) extrasHooks(phpVer string) extras.Hooks {
	return extras.Hooks{
		UI:       e.ui,
		Prompter: e.prompter,
		PMA:      func(ctx context.Context) error { return e.stack.PMA().Install(ctx) },
		Composer: func(ctx context.Context) error { return e.stack.Composer().Install(ctx, phpVer) },
		Certbot:  func(ctx context.Context) error { return e.stack.Distro.CertbotInstall(ctx) },
		WP: func(ctx context.Context, domain string) error {
			_, err := e.stack.WP().Install(ctx, site.AddOptions{Domain: domain, PHP: phpVer})
			return err
		},
		Laravel: func(ctx context.Context, domain string) error {
			_, err := e.stack.Laravel().New(ctx, site.AddOptions{Domain: domain, PHP: phpVer})
			return err
		},
		Panel: func(ctx context.Context, domain string) error {
			return e.stack.Panel().Install(ctx, panelInstallOpts(domain, ""))
		},
	}
}

func (e *cliEnv) nginxVersion() string {
	res, err := e.runner.Run(e.ctx, sys.Cmd{Name: "nginx", Args: []string{"-v"}})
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
