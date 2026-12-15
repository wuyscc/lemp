package cli

import (
	"errors"
	"os"
	"os/signal"
	"syscall"

	"github.com/spf13/cobra"

	"meow/internal/core/hostsecurity"
)

func newClamAVCommands(h Host) []*cobra.Command {
	installWorker := cliRun(h, func(e *cliEnv, _ []string) error {
		d, err := e.stack.EnsureDistro()
		if err != nil {
			return err
		}
		m := hostsecurity.Manager{Root: e.root, Runner: e.runner}
		return m.InstallClamAV(e.ctx, d, e.ui.DryRun())
	})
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
			return m.RunClamAVJob(ctx, args[0], domain, func() error { return installWorker(cmd, nil) })
		}),
	}
	return []*cobra.Command{install, update, scan, worker}
}
