package cli

import (
	"github.com/spf13/cobra"
)

func newSecurityCmd(h Host) *cobra.Command {
	root := &cobra.Command{
		Use:     "security",
		Short:   "harden   configure firewall and fail2ban",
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
	return root
}
