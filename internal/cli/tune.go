package cli

import (
	"path/filepath"

	"github.com/spf13/cobra"

	"meow/internal/core/prompt"
	"meow/internal/core/tune"
)

func newTuneCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:     "tune",
		Short:   "size DB, PHP-FPM and nginx for this server's RAM/CPU",
		GroupID: groupSetup,
		Args:    cobra.NoArgs,
	}
	show := cmd.Flags().Bool("show", false, "preview sizing without writing configs")
	cmd.Flags().Bool("dry-run", false, "preview changes without modifying the system")
	cmd.RunE = cliRun(func(e *cliEnv, _ []string) error {
		if _, err := e.loadInstalled(); err != nil {
			return err
		}
		showOnly := *show || e.getenv("MEOW_SHOW_ONLY") == "1"
		return e.runTune(showOnly)
	})
	return cmd
}

func (e *cliEnv) runTune(showOnly bool) error {
	haveDB := e.stack.Env != nil && e.stack.Env.DB.Engine != ""
	role := "web"
	if haveDB {
		var err error
		role, err = e.prompter.Choose("ROLE", "What will this server mainly do?", "shared", []prompt.Option{
			{Value: "web", Label: "Mostly websites (small database)"},
			{Value: "shared", Label: "Websites and database together (balanced)"},
			{Value: "db", Label: "Database-heavy"},
		})
		if err != nil {
			return err
		}
	}

	avgMB := getenvInt(e.getenv, "MEOW_AVG_MB")
	if avgMB <= 0 {
		avgMB = 64
	}
	ramMB, cpus := tune.Detect(
		func(p string) ([]byte, error) {
			if e.root != "" {
				return e.readFile(filepath.Join(e.root, p))
			}
			return e.readFile(p)
		},
		e.numCPU,
		getenvInt(e.getenv, "MEOW_RAM_MB"),
		getenvInt(e.getenv, "MEOW_CPUS"),
	)

	engine := ""
	if e.stack.Env != nil {
		engine = e.stack.Env.DB.Engine
	}
	in := tune.Inputs{
		RAMMB:   ramMB,
		CPUs:    cpus,
		Role:    role,
		AvgMB:   avgMB,
		HavePHP: e.stack.Env != nil && len(e.stack.Env.PHP) > 0,
		HaveDB:  haveDB,
		Engine:  engine,
	}
	plan := tune.Calc(in)
	if showOnly {
		plan.Report(in, e.out)
		return nil
	}
	e.ui.Title("Tuning")
	return e.stack.TuneApplier().All(e.ctx, in, plan)
}
