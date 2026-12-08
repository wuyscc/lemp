package cli

import (
	"encoding/json"
	"fmt"

	"github.com/spf13/cobra"

	"meow/internal/core/isolation"
)

func newIsolationCmd(h Host) *cobra.Command {
	root := &cobra.Command{
		Use:     "isolation",
		Short:   "status | enable | disable   prepare the server for isolated sites",
		GroupID: groupSetup,
	}
	root.PersistentFlags().Bool("dry-run", false, "preview changes without modifying the system")

	status := &cobra.Command{
		Use:   "status",
		Short: "show whether the server is ready for isolated sites",
		Args:  cobra.NoArgs,
		RunE: cliRun(h, func(e *cliEnv, _ []string) error {
			if _, err := e.loadInstalled(); err != nil {
				return err
			}
			sites, err := isolation.RegistryAt(e.root).List()
			if err != nil {
				return err
			}
			state := "disabled"
			if e.stack.Isolation().Enabled() {
				state = "enabled"
			}
			fmt.Fprintf(e.out, "Isolation: %s\nIsolated sites: %d\n", state, len(sites))
			return nil
		}),
	}

	enable := &cobra.Command{
		Use:   "enable",
		Short: "run nginx as " + isolation.WebUser + " and prepare PHP, once per server",
		Long: "Run nginx as " + isolation.WebUser + " (also in group nginx) and prepare PHP, once per server.\n\n" +
			"Existing sites stay readable through the nginx group, but a file owned by nginx\n" +
			"with an owner-only mode (0600, 0700) is no longer served: give it group read\n" +
			"(chmod g+r) or run 'meow site fix'.",
		Args: cobra.NoArgs,
		RunE: cliRun(h, func(e *cliEnv, _ []string) error {
			if _, err := e.loadInstalled(); err != nil {
				return err
			}
			if err := isolation.CheckHardlinks(e.root); err != nil {
				return err
			}
			iso := e.stack.Isolation()
			links, err := iso.RiskyLinks()
			if err != nil {
				return err
			}
			if w := isolation.APCuWarning(iso.APCu()); w != "" {
				e.ui.Warn("%s", w)
			}
			if len(links) > 0 {
				e.ui.Warn("nginx will refuse to follow these symlinks, as their owner differs from their target's:")
				for _, l := range links {
					fmt.Fprintf(e.errOut, "    %s\n", l)
				}
			}
			if e.ui.DrySkip("run nginx as " + isolation.WebUser + ", refuse foreign symlinks, set the OPcache checks and restart PHP-FPM") {
				return nil
			}
			ok, err := e.prompter.AskYN("ISOLATION", "Enable isolation? nginx will run as "+isolation.WebUser+" for every site and PHP-FPM restarts.", len(links) == 0)
			if err != nil {
				return err
			}
			if !ok {
				e.ui.Info("Cancelled.")
				return nil
			}
			if err := iso.Enable(e.ctx); err != nil {
				return err
			}
			e.ui.OK("Isolation is enabled")
			return nil
		}),
	}

	disable := &cobra.Command{
		Use:   "disable",
		Short: "run nginx as its own user again (only without isolated sites)",
		Args:  cobra.NoArgs,
		RunE: cliRun(h, func(e *cliEnv, _ []string) error {
			if _, err := e.loadInstalled(); err != nil {
				return err
			}
			if e.ui.DrySkip("run nginx as nginx again, remove the isolation settings and restart PHP-FPM") {
				return nil
			}
			if err := e.stack.Isolation().Disable(e.ctx); err != nil {
				return err
			}
			e.ui.OK("Isolation is disabled")
			return nil
		}),
	}

	root.AddCommand(status, enable, disable, newIsolationAccountCmd(h))
	return root
}

func newIsolationAccountCmd(h Host) *cobra.Command {
	cmd := &cobra.Command{
		Use:    "account",
		Short:  "create or remove a site account (used by the panel helper)",
		Hidden: true,
	}
	var wantUser string
	add := &cobra.Command{
		Use:   "add <domain>",
		Short: "provision a site account and print its registry entry as JSON",
		Args:  cobra.ExactArgs(1),
		RunE: cliRun(h, func(e *cliEnv, args []string) error {
			entry, _, err := accountProvisioner(e).Provision(e.ctx, args[0], wantUser)
			if err != nil {
				return err
			}
			return json.NewEncoder(e.out).Encode(entry)
		}),
	}
	add.Flags().StringVar(&wantUser, "user", "", "system user name for the site")

	remove := &cobra.Command{
		Use:   "remove <domain>",
		Short: "remove a site account",
		Args:  cobra.ExactArgs(1),
		RunE: cliRun(h, func(e *cliEnv, args []string) error {
			return accountProvisioner(e).Remove(e.ctx, args[0])
		}),
	}

	cmd.AddCommand(add, remove)
	return cmd
}

func accountProvisioner(e *cliEnv) isolation.Provisioner {
	if e.stack.Distro == nil {
		_, _ = e.stack.EnsureDistro()
	}
	if env, err := e.state.LoadEnv(); err == nil {
		e.stack.Env = env
	}
	return e.stack.Site().Provisioner()
}
