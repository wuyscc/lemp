package cli

import (
	"fmt"

	"github.com/spf13/cobra"

	"meow/internal/core/stack/panel"
)

func panelInstallOpts(domain, binary string) panel.InstallOptions {
	return panel.InstallOptions{Domain: domain, Binary: binary}
}

func newPanelCmd(h Host) *cobra.Command {
	root := &cobra.Command{
		Use:     "panel",
		Short:   "install | remove | passwd   web panel behind basic auth + HTTPS",
		GroupID: groupApps,
	}
	root.PersistentFlags().Bool("dry-run", false, "preview changes without modifying the system")

	install := &cobra.Command{
		Use:   "install",
		Short: "install lemp-panel behind nginx basic auth and HTTPS",
		Args:  cobra.NoArgs,
	}
	domain := install.Flags().String("domain", "", "domain for the panel (required, or MEOW_PANEL_DOMAIN)")
	binary := install.Flags().String("binary", "", "path to a local lemp-panel binary instead of downloading")
	install.RunE = cliRun(h, func(e *cliEnv, _ []string) error {
		if _, err := e.loadInstalled(); err != nil {
			return err
		}
		dom := flagOrEnv(install, "domain", "MEOW_PANEL_DOMAIN", "", e.getenv)
		_ = domain
		if dom == "" {
			var err error
			dom, err = e.prompter.Ask("PANEL_DOMAIN", "Panel domain (e.g. panel.example.com)", "")
			if err != nil || dom == "" {
				return fmt.Errorf("--domain is required (or set MEOW_PANEL_DOMAIN)")
			}
		}
		return e.stack.Panel().Install(e.ctx, panelInstallOpts(dom, *binary))
	})

	remove := &cobra.Command{
		Use:   "remove",
		Short: "remove lemp-panel",
		Args:  cobra.NoArgs,
		RunE: cliRun(h, func(e *cliEnv, _ []string) error {
			if _, err := e.loadInstalled(); err != nil {
				return err
			}
			return e.stack.Panel().Remove(e.ctx)
		}),
	}

	passwd := &cobra.Command{
		Use:   "passwd",
		Short: "rotate the panel basic-auth password",
		Args:  cobra.NoArgs,
		RunE: cliRun(h, func(e *cliEnv, _ []string) error {
			if _, err := e.loadInstalled(); err != nil {
				return err
			}
			_, err := e.stack.Panel().Passwd(e.ctx)
			return err
		}),
	}

	root.AddCommand(install, remove, passwd)
	return root
}
