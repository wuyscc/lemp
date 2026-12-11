package cli

import (
	"fmt"

	"github.com/spf13/cobra"

	"meow/internal/core/fail2ban"
)

func newSecurityCmd(h Host) *cobra.Command {
	root := &cobra.Command{
		Use:     "security",
		Short:   "harden the server and manage fail2ban",
		GroupID: groupSetup,
	}
	root.PersistentFlags().Bool("dry-run", false, "preview changes without modifying the system")

	root.AddCommand(&cobra.Command{
		Use:   "harden",
		Short: "turn on the firewall and fail2ban for SSH and nginx",
		Long: `Turn on the firewall with SSH, HTTP and HTTPS allowed, and set up fail2ban
jails for failed SSH logins, failed nginx basic-auth logins and bot scans.
Run it with sudo; use --dry-run to see the changes first.`,
		Example: `  meow security harden --dry-run
  meow security harden`,
		Args: cobra.NoArgs,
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
		Use:   "status",
		Short: "list fail2ban jails and their banned IPs",
		Long:  "Print each fail2ban jail with its count of banned IPs and the IPs themselves. Run it with sudo.",
		Args:  cobra.NoArgs,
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
		short, long := "block an IP address in a fail2ban jail", "Add IP to the ban list of JAIL so fail2ban blocks it. Run it with sudo."
		if action == "unban" {
			short, long = "remove an IP address from a fail2ban jail", "Remove IP from the ban list of JAIL so it can connect again. Run it with sudo."
		}
		root.AddCommand(&cobra.Command{
			Use:     action + " JAIL IP",
			Short:   short,
			Long:    long,
			Example: fmt.Sprintf("  meow security fail2ban %s sshd 203.0.113.7", action),
			Args:    cobra.ExactArgs(2),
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
