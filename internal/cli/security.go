package cli

import (
	"fmt"

	"github.com/spf13/cobra"

	"meow/internal/core/fail2ban"
)

func newSecurityCmd(h Host) *cobra.Command {
	root := &cobra.Command{
		Use:     "security",
		Short:   "harden | fail2ban",
		GroupID: groupSetup,
	}
	root.PersistentFlags().Bool("dry-run", false, "preview changes without modifying the system")

	root.AddCommand(&cobra.Command{
		Use:   "harden",
		Short: "harden firewall and fail2ban for SSH and nginx",
		Args:  cobra.NoArgs,
		RunE: cliRun(h, func(e *cliEnv, _ []string) error {
			e.ui.Title("Hardening security")
			if err := e.stack.HardenSecurity(e.ctx, e.ui.DryRun()); err != nil {
				return err
			}
			e.ui.OK("Security hardening complete")
			return nil
		}),
	})
	root.AddCommand(newFail2banCmd(h))
	return root
}

func newFail2banCmd(h Host) *cobra.Command {
	root := &cobra.Command{Use: "fail2ban", Short: "show jails and manage IP bans"}
	root.AddCommand(&cobra.Command{
		Use: "status", Args: cobra.NoArgs,
		RunE: cliRun(h, func(e *cliEnv, _ []string) error {
			status, err := (fail2ban.Client{Runner: e.runner, Env: []string{"LC_ALL=C"}}).Status(e.ctx)
			if err != nil {
				return err
			}
			switch {
			case !status.Installed:
				return fmt.Errorf("Fail2ban is not installed")
			case !status.Running:
				return fmt.Errorf("Fail2ban is not running")
			}
			for _, jail := range status.Jails {
				fmt.Fprintf(e.out, "%s: %d banned %v\n", jail.Name, jail.CurrentlyBanned, jail.BannedIPs)
			}
			return nil
		}),
	})
	for _, action := range []string{"ban", "unban"} {
		root.AddCommand(&cobra.Command{
			Use: action + " JAIL IP", Args: cobra.ExactArgs(2),
			RunE: cliRun(h, func(e *cliEnv, args []string) error {
				ip, err := fail2ban.Validate(args[0], args[1])
				if err != nil {
					return err
				}
				if e.ui.DrySkip(fmt.Sprintf("%s %s in %s", action, ip, args[0])) {
					return nil
				}
				return (fail2ban.Client{Runner: e.runner, Env: []string{"LC_ALL=C"}}).Change(e.ctx, args[0], ip.String(), action == "ban")
			}),
		})
	}
	return root
}
