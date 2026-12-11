package cli

import (
	"github.com/spf13/cobra"

	"meow/internal/core/stack"
	"meow/internal/core/sys"
	"meow/internal/core/ui"
)

func newTuneCmd(h Host) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "tune",
		Short: "size the database, PHP-FPM and nginx for this server",
		Long: `Rewrite database, PHP-FPM and nginx settings to fit this server's memory and
CPU count, then restart or reload each service to apply them. Run it with
sudo after you resize the server; use --show to see the sizing first.`,
		Example: `  meow tune --show
  meow tune`,
		GroupID: groupSetup,
		Args:    cobra.NoArgs,
	}
	show := cmd.Flags().Bool("show", false, "preview sizing without writing configs")
	cmd.Flags().Bool("dry-run", false, "preview changes without modifying the system")
	cmd.RunE = cliRun(h, func(e *cliEnv, _ []string) error {
		if _, err := e.loadInstalled(); err != nil {
			return err
		}
		showOnly := *show || e.getenv("MEOW_SHOW_ONLY") == "1"
		return e.runTune(showOnly)
	})
	return cmd
}

func chooseTuneRole(prompter *ui.Prompter) (string, error) {
	return prompter.Choose("ROLE", "What will this server mainly do?", "shared", []ui.Option{
		{Value: "web", Label: "Mostly websites (small database)"},
		{Value: "shared", Label: "Websites and database together (balanced)"},
		{Value: "db", Label: "Database-heavy"},
	})
}

func (e *cliEnv) runTune(showOnly bool) error {
	haveDB := e.stack.Env != nil && e.stack.Env.DB.Engine != ""
	role := "web"
	if haveDB {
		var err error
		role, err = chooseTuneRole(e.prompter)
		if err != nil {
			return err
		}
	}

	opts := e.tuneOptions(role)
	if showOnly {
		in, plan := e.stack.TunePlan(opts)
		plan.Report(in, e.out)
		return nil
	}
	e.ui.Title("Tuning")
	return e.stack.TuneAll(e.ctx, opts)
}

func (e *cliEnv) tuneOptions(role string) stack.TuneOptions {
	root := sys.NewRoot(e.root)
	return stack.TuneOptions{
		Role:   role,
		RAMMB:  getenvInt(e.getenv, "MEOW_RAM_MB"),
		CPUs:   getenvInt(e.getenv, "MEOW_CPUS"),
		AvgMB:  getenvInt(e.getenv, "MEOW_AVG_MB"),
		NumCPU: e.numCPU,
		ReadFile: func(p string) ([]byte, error) {
			return e.readFile(root.Path(p))
		},
	}
}
