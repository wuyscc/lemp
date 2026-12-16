package cli

import (
	"errors"
	"fmt"
	"regexp"
	"time"

	"github.com/spf13/cobra"

	"meow/internal/core/fail2ban"
	"meow/internal/core/hostsecurity"
	"meow/internal/core/stack"
	"meow/internal/core/sys"
)

func newSecurityCmd(h Host) *cobra.Command {
	root := &cobra.Command{
		Use:     "security",
		Short:   "harden the server and manage fail2ban",
		GroupID: groupSetup,
	}
	root.PersistentFlags().Bool("dry-run", false, "preview changes without modifying the system")

	var firewall string
	var ports []int
	harden := &cobra.Command{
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
			sshPort := stack.DetectSSHPort(e.root, e.ctx, e.runner)
			switch firewall {
			case "nftables":
				if e.ui.DrySkip(fmt.Sprintf("stage native nftables with SSH, HTTP, HTTPS and extra TCP ports %v", ports)) {
					return nil
				}
				e.ui.Warn("Native firewall hardening allows only SSH (port %d), HTTP (80), HTTPS (443), and any --allow-tcp ports. Keep this SSH session open and ensure you have console recovery access before confirming.", sshPort)
				pending, err := e.stack.StageNativeFirewall(e.ctx, ports)
				if err != nil {
					return err
				}
				fmt.Fprintf(e.out, "Firewall trial active until %s. Test a new SSH connection and panel access before confirming.\n", pending.Deadline.Format(time.RFC3339))
				fmt.Fprintf(e.out, "Confirm: sudo meow security confirm %s\nCancel: sudo meow security cancel %s\n", pending.ID, pending.ID)
				return nil
			case "auto":
				if len(ports) != 0 {
					return errors.New("--allow-tcp requires --firewall nftables")
				}
			default:
				return errors.New("--firewall must be auto or nftables")
			}
			if !e.ui.DryRun() {
				e.ui.Warn("Firewall and Fail2ban hardening allows only SSH (port %d), HTTP (80), and HTTPS (443). Keep this SSH session open, verify a new SSH login before closing it, and ensure you have console recovery access to avoid lockout.", sshPort)
			}
			if err := e.stack.HardenSecurity(e.ctx, e.ui.DryRun()); err != nil {
				return err
			}
			e.ui.OK("Security hardening complete")
			return nil
		}),
	}
	harden.Flags().StringVar(&firewall, "firewall", "auto", "auto or native nftables (staged for confirmation)")
	harden.Flags().IntSliceVar(&ports, "allow-tcp", nil, "additional TCP ports for the native firewall")
	root.AddCommand(harden, newFail2banCmd(h))
	for _, name := range []string{"confirm", "cancel", "recover"} {
		root.AddCommand(&cobra.Command{
			Use: name + " CHANGE_ID", Short: "complete or roll back a staged host security change",
			Hidden: name == "recover", Args: cobra.ExactArgs(1),
			RunE: runHostSecurity(h, func(m hostsecurity.Manager, cmd *cobra.Command, args []string) error {
				boot := name == "recover" && args[0] == "boot"
				if !boot && !hostSecurityID.MatchString(args[0]) {
					return errors.New("invalid security change ID")
				}
				if name == "recover" && !boot {
					return m.Recover(cmdCtx(cmd), args[0])
				}
				return m.Finish(cmdCtx(cmd), args[0], name == "confirm", boot)
			}),
		})
	}
	root.AddCommand(&cobra.Command{Use: "nft-load", Short: "load the confirmed native nftables policy", Hidden: true, Args: cobra.NoArgs,
		RunE: runHostSecurity(h, func(m hostsecurity.Manager, cmd *cobra.Command, _ []string) error {
			return m.LoadNft(cmdCtx(cmd))
		}),
	})
	root.AddCommand(&cobra.Command{Use: "probe-monitor-run", Short: "process passive web probe observations", Hidden: true, Args: cobra.NoArgs,
		RunE: runHostSecurity(h, func(m hostsecurity.Manager, cmd *cobra.Command, _ []string) error {
			if _, err := m.Runner.Run(cmdCtx(cmd), sys.Cmd{Name: "getenforce"}); err == nil {
				m.Family = "rhel"
			}
			return m.RunProbeMonitor(cmdCtx(cmd))
		}),
	})
	root.AddCommand(newClamAVCommands(h)...)

	return root
}

var hostSecurityID = regexp.MustCompile(`^[0-9a-f]{24}$`)

// Recovery must work before the services and installer state are available.
func runHostSecurity(h Host, run func(hostsecurity.Manager, *cobra.Command, []string) error) func(*cobra.Command, []string) error {
	h = h.withDefaults()
	return func(cmd *cobra.Command, args []string) error {
		if h.Geteuid() != 0 {
			return errors.New("run as root")
		}
		if dry, _ := cmd.Flags().GetBool("dry-run"); dry {
			return nil
		}
		return run(hostsecurity.Manager{Root: sys.NewRoot(h.Root).String(), Runner: h.Runner}, cmd, args)
	}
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
