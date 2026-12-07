package cli

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"meow/internal/core/stack"
	"meow/internal/core/stack/php"
	"meow/internal/core/ui"
	"meow/internal/core/versions"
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
	if e.dry {
		e.ui.Info("Dry-run mode: no changes will be made to the system")
	}

	nginxTrack, err := e.prompter.Choose("NGINX_TRACK", "Nginx release track", "stable", []ui.Option{
		{Value: "stable", Label: "Stable (recommended)"},
		{Value: "mainline", Label: "Mainline (latest features)"},
	})
	if err != nil {
		return err
	}
	if nginxTrack != "stable" && nginxTrack != "mainline" {
		return fmt.Errorf("invalid nginx track %q (choose stable or mainline)", nginxTrack)
	}

	dbEngine, err := e.prompter.Choose("DB_ENGINE", "Database engine", "mariadb", []ui.Option{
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
	if err := e.stack.PreflightDB(e.ctx, dbEngine); err != nil {
		return err
	}

	allowEOL := e.getenv("MEOW_ALLOW_EOL") == "1"
	phpVer, err := finder.Pick(e.ctx, e.prompter, "PHP_VERSION", "php", "PHP version", allowEOL)
	if err != nil {
		return err
	}

	phpVers, err := e.pickExtraPHPVersions(finder, phpVer, allowEOL)
	if err != nil {
		return err
	}

	tuneRole := "web"
	if dbEngine != "none" {
		tuneRole, err = chooseTuneRole(e.prompter)
		if err != nil {
			return err
		}
	}

	nginxLabel := "nginx"
	if nginxTrack == "mainline" {
		nginxLabel = "nginx (mainline)"
	}
	phpLabel := strings.Join(phpVers, ", ")
	dbLabel := ""
	if dbEngine != "none" {
		dbLabel = dbEngine + " " + dbVer
		e.ui.Info("Plan: %s + %s + PHP %s", nginxLabel, dbLabel, phpLabel)
	} else {
		e.ui.Info("Plan: %s + PHP %s", nginxLabel, phpLabel)
	}
	selected, err := stack.SelectExtras(e.prompter, e.getenv)
	if err != nil {
		return err
	}
	if len(selected) > 0 {
		e.ui.Info("Selected extras: %v", selected)
	}
	e.ui.StepsTotal(7)

	res, err := e.stack.Install(e.ctx, stack.InstallPlan{
		NginxTrack:  nginxTrack,
		DBEngine:    dbEngine,
		DBVersion:   dbVer,
		PHPVersion:  phpVer,
		PHPVersions: phpVers,
		TuneRole:    tuneRole,
		Dry:         e.dry,
	})
	if err != nil {
		return fmt.Errorf("stack setup stopped: %w", err)
	}

	e.ui.Step("Extras")
	if len(selected) == 0 {
		e.ui.Info("No extras selected")
	}
	if err := stack.RunExtras(e.ctx, selected, res.PHPVersion, e.ui, e.prompter, e.stack); err != nil {
		return fmt.Errorf("core stack installed; optional setup stopped: %w", err)
	}

	if !e.dry {
		if active, _, err := d.FirewallStatus(e.ctx); err == nil && !active {
			e.ui.Info("To enable the firewall later, run sudo meow security harden")
		}
	}
	e.ui.Summary("meow install finished",
		"nginx", res.NginxVersion,
		"Database", dbLabel,
		"PHP", strings.Join(res.PHPVersions, ", "),
		"Duration", time.Since(start).Round(time.Second).String(),
		"Next", "meow site add example.com --db",
		"Status", "meow status",
		"Log", e.ui.LogPath(),
	)
	return nil
}

func (e *cliEnv) pickExtraPHPVersions(finder *versions.Finder, primary string, allowEOL bool) ([]string, error) {
	phpVers := []string{primary}
	if extra := strings.TrimSpace(e.getenv("MEOW_PHP_EXTRA")); extra != "" {
		for _, part := range strings.Split(extra, ",") {
			v := strings.TrimSpace(part)
			if v == "" || slices.Contains(phpVers, v) {
				continue
			}
			if !php.ValidVersion(v) {
				return nil, fmt.Errorf("invalid PHP version %q in MEOW_PHP_EXTRA (expected like 8.3)", v)
			}
			phpVers = append(phpVers, v)
		}
		return phpVers, nil
	}
	if e.getenv("MEOW_YES") == "1" || (!e.isTTY() && e.prompter.In == nil) {
		return phpVers, nil
	}
	for {
		more, err := e.prompter.AskYN("PHP_ADD_MORE", "Install an additional PHP version?", false)
		if err != nil {
			if errors.Is(err, ui.ErrNoInput) {
				break
			}
			return nil, err
		}
		if !more {
			break
		}
		extraVer, err := finder.PickExcluding(e.ctx, e.prompter, "PHP_EXTRA_VERSION", "php", "Additional PHP version", allowEOL, phpVers)
		if err != nil {
			if errors.Is(err, ui.ErrNoInput) || errors.Is(err, versions.ErrNoChoices) {
				break
			}
			return nil, err
		}
		if !slices.Contains(phpVers, extraVer) {
			phpVers = append(phpVers, extraVer)
		}
	}
	return phpVers, nil
}
