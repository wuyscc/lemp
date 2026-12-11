package cli

import (
	"fmt"

	"github.com/spf13/cobra"

	"meow/internal/core/stack/panel"
)

func newPanelCmd(h Host) *cobra.Command {
	root := &cobra.Command{
		Use:     "panel",
		Short:   "install, remove and manage the web control panel",
		GroupID: groupApps,
	}
	root.PersistentFlags().Bool("dry-run", false, "preview changes without modifying the system")

	install := &cobra.Command{
		Use:   "install",
		Short: "install the web control panel behind nginx",
		Long: `Install meow-panel and serve it on its own domain through nginx, with a
Let's Encrypt certificate unless you pass --http. It asks for the domain when
neither --domain nor MEOW_PANEL_DOMAIN is set. Run it with sudo.`,
		Example: `  meow panel install --domain panel.example.com
  meow panel install --domain panel.example.com --dry-run`,
		Args: cobra.NoArgs,
	}
	domain := install.Flags().String("domain", "", "domain for the panel (required, or MEOW_PANEL_DOMAIN)")
	binary := install.Flags().String("binary", "", "path to a local meow-panel binary instead of downloading")
	publicHTTP := install.Flags().Bool("http", false, "serve the panel over public HTTP without TLS")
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
		opts, err := e.preparePanel(e.prompter, panel.InstallOptions{Domain: dom, Binary: *binary, HTTP: *publicHTTP}, true)
		if err != nil {
			return err
		}
		reviewPanel(e.ui, opts)
		if e.isTTY() && !e.dry && e.getenv("MEOW_YES") != "1" {
			ok, err := e.prompter.Confirm("INSTALL_CONFIRM", "Install the panel with these settings?")
			if err != nil || !ok {
				return err
			}
		}
		_, err = opts.install(e.ctx, e.stack.Panel(), e.ui)
		return err
	})

	remove := &cobra.Command{
		Use:     "remove",
		Short:   "remove the web control panel",
		Long:    "Stop meow-panel and remove its services, binary and nginx site. Panel data stays on disk. Run it with sudo.",
		Example: "  meow panel remove --dry-run\n  meow panel remove",
		Args:    cobra.NoArgs,
		RunE: cliRun(h, func(e *cliEnv, _ []string) error {
			if _, err := e.loadInstalled(); err != nil {
				return err
			}
			return e.stack.Panel().Remove(e.ctx)
		}),
	}

	passwd := &cobra.Command{
		Use:     "passwd",
		Short:   "set a new basic-auth password for the panel",
		Long:    "Generate a new password for the nginx basic-auth login in front of the panel and print it. Run it with sudo.",
		Example: "  meow panel passwd",
		Args:    cobra.NoArgs,
		RunE: cliRun(h, func(e *cliEnv, _ []string) error {
			if _, err := e.loadInstalled(); err != nil {
				return err
			}
			_, err := e.stack.Panel().Passwd(e.ctx)
			return err
		}),
	}

	root.AddCommand(install, remove, passwd, newPanelResetPasswordCmd(h))
	return root
}
