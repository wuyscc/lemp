package cli

import (
	"fmt"
	"time"

	"github.com/spf13/cobra"

	"meow/internal/core/stack"
	"meow/internal/core/ui"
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

	tuneRole := "web"
	if dbEngine != "none" {
		tuneRole, err = chooseTuneRole(e.prompter)
		if err != nil {
			return err
		}
	}

	dbLabel := ""
	if dbEngine != "none" {
		dbLabel = dbEngine + " " + dbVer
		e.ui.Info("Plan: nginx + %s + PHP %s", dbLabel, phpVer)
	} else {
		e.ui.Info("Plan: nginx + PHP %s", phpVer)
	}
	e.ui.StepsTotal(6)

	res, err := e.stack.Install(e.ctx, stack.InstallPlan{
		DBEngine:   dbEngine,
		DBVersion:  dbVer,
		PHPVersion: phpVer,
		TuneRole:   tuneRole,
		Dry:        e.dry,
	})
	if err != nil {
		return err
	}

	e.ui.Step("Extras")
	selected, err := stack.SelectExtras(e.prompter, e.getenv)
	if err != nil {
		return err
	}
	if len(selected) == 0 {
		e.ui.Info("No extras selected")
	}
	if err := stack.RunExtras(e.ctx, selected, res.PHPVersion, e.ui, e.prompter, e.stack); err != nil {
		return err
	}

	e.ui.Summary("meow install finished",
		"nginx", res.NginxVersion,
		"Database", dbLabel,
		"PHP", res.PHPVersion,
		"Duration", time.Since(start).Round(time.Second).String(),
		"Next", "meow site add example.com --db",
		"Status", "meow status",
		"Log", e.ui.LogPath(),
	)
	return nil
}
