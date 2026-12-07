package cli

import (
	"fmt"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"meow/internal/core/stack"
	"meow/internal/core/state"
)

func newServiceCmd(h Host) *cobra.Command {
	root := &cobra.Command{
		Use:     "service",
		Short:   "status | start | stop | restart | reload   manage stack systemd services",
		GroupID: groupSetup,
	}
	root.PersistentFlags().Bool("dry-run", false, "preview changes without modifying the system")

	status := &cobra.Command{
		Use:   "status [UNIT]",
		Short: "show status of stack services or a specific unit",
		Args:  cobra.MaximumNArgs(1),
		RunE: cliRun(h, func(e *cliEnv, args []string) error {
			env, err := e.loadInstalled()
			if err != nil {
				return err
			}
			var units []string
			if len(args) == 0 {
				units = stackServiceUnits(e, env)
			} else {
				units, err = resolveServiceUnits(e, env, args[0])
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
			Args:  cobra.ExactArgs(1),
			RunE: cliRun(h, func(e *cliEnv, args []string) error {
				env, err := e.loadInstalled()
				if err != nil {
					return err
				}
				units, err := resolveServiceUnits(e, env, args[0])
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

func stackServiceUnits(e *cliEnv, env *state.Env) []string {
	units := []string{"nginx"}
	if db := stack.DBServiceUnit(env); db != "" {
		units = append(units, db)
	}
	units = append(units, stack.PHPServiceUnits(env, e.stack.Distro)...)
	return units
}

func resolveServiceUnits(e *cliEnv, env *state.Env, target string) ([]string, error) {
	t := strings.TrimSpace(target)
	if t == "" || strings.ContainsAny(t, " \t\n\r") {
		return nil, fmt.Errorf("invalid service unit %q", target)
	}
	switch t {
	case "nginx":
		return []string{"nginx"}, nil
	case "db":
		if u := stack.DBServiceUnit(env); u != "" {
			return []string{u}, nil
		}
		return nil, fmt.Errorf("no database service is installed")
	case "php":
		units := stack.PHPServiceUnits(env, e.stack.Distro)
		if len(units) == 0 {
			return nil, fmt.Errorf("no PHP-FPM service is installed")
		}
		return units, nil
	default:
		return []string{t}, nil
	}
}
