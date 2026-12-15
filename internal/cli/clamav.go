package cli

import (
	"context"
	"errors"
	"os"
	"os/signal"
	"slices"
	"syscall"

	"github.com/spf13/cobra"

	"meow/internal/core/hostsecurity"
	"meow/internal/core/sys"
)

func newClamAVCommands(h Host) []*cobra.Command {
	installPackages := func(e *cliEnv, _ []string) error {
		d, err := e.stack.EnsureDistro()
		if err != nil {
			return err
		}
		m := hostsecurity.Manager{Root: e.root, Runner: e.runner}
		return m.InstallClamAV(e.ctx, d, e.ui.DryRun())
	}
	installWorker := cliRun(h, installPackages)
	install := &cobra.Command{
		Use: "clam-install", Short: "install ClamAV and the official signature updater", Args: cobra.NoArgs,
		RunE: installWorker,
	}
	update := &cobra.Command{
		Use: "clam-update", Short: "refresh configured ClamAV databases", Args: cobra.NoArgs,
		RunE: runHostSecurity(h, func(m hostsecurity.Manager, cmd *cobra.Command, _ []string) error {
			return m.UpdateClamAV(cmdCtx(cmd))
		}),
	}
	scan := &cobra.Command{
		Use: "clam-scan [domain]", Short: "scan managed sites with ClamAV", Args: cobra.MaximumNArgs(1),
		RunE: runHostSecurity(h, func(m hostsecurity.Manager, cmd *cobra.Command, args []string) error {
			domain := ""
			if len(args) == 1 {
				domain = args[0]
				if domain == "" {
					return errors.New("empty scan domain")
				}
			}
			ctx, stop := signal.NotifyContext(cmdCtx(cmd), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
			defer stop()
			return m.ScanClamAV(ctx, domain)
		}),
	}
	var jobID string
	worker := &cobra.Command{
		Use: hostsecurity.ClamAVWorkerCommand + " <kind> [domain]", Short: "run a ClamAV background job", Hidden: true, Args: cobra.RangeArgs(1, 2),
		RunE: runHostSecurity(h, func(m hostsecurity.Manager, cmd *cobra.Command, args []string) error {
			domain := ""
			if len(args) == 2 {
				domain = args[1]
				if domain == "" {
					return errors.New("empty scan domain")
				}
			}
			ctx, stop := signal.NotifyContext(cmdCtx(cmd), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
			defer stop()
			cmd.SetContext(ctx)
			if jobID != "" {
				return m.RunClamAVConsoleJob(ctx, jobID, args[0], domain, func(ctx context.Context) error {
					cmd.SetContext(ctx)
					workerHost := h.withDefaults()
					runner := workerHost.Runner
					out := hostsecurity.ClamAVConsoleOutput(ctx)
					workerHost.Runner = sys.RunnerFunc(func(ctx context.Context, command sys.Cmd) (sys.Result, error) {
						if (command.Name == "apt-get" || command.Name == "dnf") && slices.Contains(command.Args, "install") {
							command.Stdout, command.Stderr = out, out
						}
						return runner.Run(ctx, command)
					})
					return cliRun(workerHost, installPackages)(cmd, nil)
				})
			}
			return m.RunClamAVJob(ctx, args[0], domain, func() error { return installWorker(cmd, nil) })
		}),
	}
	worker.Flags().StringVar(&jobID, "job-id", "", "admitted ClamAV console job")
	return []*cobra.Command{install, update, scan, worker}
}
