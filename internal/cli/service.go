package cli

import (
	"fmt"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"meow/internal/core/stack"
)

func newServiceCmd(h Host) *cobra.Command {
	root := &cobra.Command{
		Use:     "service",
		Short:   "check, start, stop and restart stack services",
		GroupID: groupSetup,
	}
	root.PersistentFlags().Bool("dry-run", false, "preview changes without modifying the system")

	status := &cobra.Command{
		Use:   "status [UNIT]",
		Short: "show whether stack services are running and enabled",
		Long: `Show whether each stack service is running and enabled at boot. Name nginx,
db, php or a systemd unit to show only that service. Run it with sudo.`,
		Example: `  meow service status
  meow service status php`,
		Args: cobra.MaximumNArgs(1),
		RunE: cliRun(h, func(e *cliEnv, args []string) error {
			env, err := e.loadInstalled()
			if err != nil {
				return err
			}
			var units []string
			if len(args) == 0 {
				units = stack.ServiceUnits(env, e.stack.Distro)
			} else {
				units, err = stack.ResolveServiceUnits(env, e.stack.Distro, args[0])
				if err != nil {
					return err
				}
			}
			w := tabwriter.NewWriter(e.out, 0, 4, 2, ' ', 0)
			fmt.Fprintln(w, "SERVICE\tSTATUS\tENABLED")
			for _, u := range units {
				active := "inactive"
				if e.stack.Svc.Active(e.ctx, u) {
					active = "active"
				}
				enabled := "disabled"
				if e.stack.Svc.Enabled(e.ctx, u) {
					enabled = "enabled"
				}
				fmt.Fprintf(w, "%s\t%s\t%s\n", u, active, enabled)
			}
			return w.Flush()
		}),
	}

	actionCmd := func(use, short string, fn func(e *cliEnv, unit string) error) *cobra.Command {
		return &cobra.Command{
			Use:   use + " UNIT",
			Short: short,
			Long: "Run systemctl " + use + ` on UNIT. UNIT is nginx, db, php or a systemd unit
name; php covers every installed PHP-FPM version. Run it with sudo.`,
			Example: "  meow service " + use + " nginx\n  meow service " + use + " php --dry-run",
			Args:    cobra.ExactArgs(1),
			RunE: cliRun(h, func(e *cliEnv, args []string) error {
				env, err := e.loadInstalled()
				if err != nil {
					return err
				}
				units, err := stack.ResolveServiceUnits(env, e.stack.Distro, args[0])
				if err != nil {
					return err
				}
				for _, u := range units {
					if err := fn(e, u); err != nil {
						return err
					}
				}
				return nil
			}),
		}
	}

	root.AddCommand(
		status,
		actionCmd("start", "start a service (nginx, db, php, or unit name)", func(e *cliEnv, unit string) error {
			return e.stack.Svc.Start(e.ctx, unit)
		}),
		actionCmd("stop", "stop a service (nginx, db, php, or unit name)", func(e *cliEnv, unit string) error {
			return e.stack.Svc.Stop(e.ctx, unit)
		}),
		actionCmd("restart", "restart a service (nginx, db, php, or unit name)", func(e *cliEnv, unit string) error {
			return e.stack.Svc.Restart(e.ctx, unit)
		}),
		actionCmd("reload", "reload a service (nginx, db, php, or unit name)", func(e *cliEnv, unit string) error {
			return e.stack.Svc.Reload(e.ctx, unit)
		}),
	)
	return root
}
