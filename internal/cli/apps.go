package cli

import (
	"github.com/spf13/cobra"

	"meow/internal/core/stack/certbot"
	"meow/internal/core/stack/site"
)

func newPMACmd(h Host) *cobra.Command {
	root := &cobra.Command{
		Use:     "pma",
		Short:   "install | remove | attach DOMAIN   phpMyAdmin at /pma, behind a generated htpasswd login",
		GroupID: groupApps,
	}
	root.PersistentFlags().Bool("dry-run", false, "preview changes without modifying the system")

	root.AddCommand(
		&cobra.Command{
			Use:   "install",
			Short: "install phpMyAdmin",
			Args:  cobra.NoArgs,
			RunE: cliRun(h, func(e *cliEnv, _ []string) error {
				if _, err := e.loadInstalled(); err != nil {
					return err
				}
				return e.stack.PMA().Install(e.ctx)
			}),
		},
		&cobra.Command{
			Use:   "remove",
			Short: "remove phpMyAdmin",
			Args:  cobra.NoArgs,
			RunE: cliRun(h, func(e *cliEnv, _ []string) error {
				if _, err := e.loadInstalled(); err != nil {
					return err
				}
				return e.stack.PMA().Remove(e.ctx)
			}),
		},
		&cobra.Command{
			Use:   "attach DOMAIN",
			Short: "attach /pma to an existing site",
			Args:  cobra.ExactArgs(1),
			RunE: cliRun(h, func(e *cliEnv, args []string) error {
				if _, err := e.loadInstalled(); err != nil {
					return err
				}
				return e.stack.PMA().Attach(e.ctx, args[0])
			}),
		},
	)
	return root
}

func newComposerCmd(h Host) *cobra.Command {
	root := &cobra.Command{
		Use:     "composer",
		Short:   "install   Composer (installer signature verified)",
		GroupID: groupApps,
	}
	root.PersistentFlags().Bool("dry-run", false, "preview changes without modifying the system")

	root.AddCommand(&cobra.Command{
		Use:   "install",
		Short: "install Composer",
		Args:  cobra.NoArgs,
		RunE: cliRun(h, func(e *cliEnv, _ []string) error {
			if _, err := e.loadInstalled(); err != nil {
				return err
			}
			return e.stack.Composer().Install(e.ctx, e.stack.DefaultPHP())
		}),
	})
	return root
}

func newWPCmd(h Host) *cobra.Command {
	root := &cobra.Command{
		Use:     "wp",
		Short:   "install DOMAIN   new WordPress site with database and wp-cli",
		GroupID: groupApps,
	}
	root.PersistentFlags().Bool("dry-run", false, "preview changes without modifying the system")

	install := &cobra.Command{
		Use:   "install DOMAIN",
		Short: "install a new WordPress site",
		Args:  cobra.ExactArgs(1),
	}
	phpVer := install.Flags().String("php", "", "PHP version (default: installed PHP)")
	siteUser := install.Flags().String("user", "", "account for the site (default: s_DOMAIN)")
	install.RunE = cliRun(h, func(e *cliEnv, args []string) error {
		if _, err := e.loadInstalled(); err != nil {
			return err
		}
		ver := flagOrEnv(install, "php", "MEOW_PHP_VERSION", e.stack.DefaultPHP(), e.getenv)
		_ = phpVer
		_, err := e.stack.WP().Install(e.ctx, site.AddOptions{
			Domain: args[0],
			PHP:    ver,
			User:   *siteUser,
		})
		return err
	})
	root.AddCommand(install)
	return root
}

func newLaravelCmd(h Host) *cobra.Command {
	root := &cobra.Command{
		Use:     "laravel",
		Short:   "new DOMAIN   new Laravel project (docroot public/)",
		GroupID: groupApps,
	}
	root.PersistentFlags().Bool("dry-run", false, "preview changes without modifying the system")

	newCmd := &cobra.Command{
		Use:   "new DOMAIN",
		Short: "create a new Laravel site",
		Args:  cobra.ExactArgs(1),
	}
	phpVer := newCmd.Flags().String("php", "", "PHP version (default: installed PHP)")
	withDB := newCmd.Flags().Bool("db", false, "create a database and user for the site")
	siteUser := newCmd.Flags().String("user", "", "account for the site (default: s_DOMAIN)")
	newCmd.RunE = cliRun(h, func(e *cliEnv, args []string) error {
		if _, err := e.loadInstalled(); err != nil {
			return err
		}
		ver := flagOrEnv(newCmd, "php", "MEOW_PHP_VERSION", e.stack.DefaultPHP(), e.getenv)
		_ = phpVer
		_, err := e.stack.Laravel().New(e.ctx, site.AddOptions{
			Domain: args[0],
			PHP:    ver,
			DB:     *withDB,
			User:   *siteUser,
		})
		return err
	})
	root.AddCommand(newCmd)
	return root
}

func newSSLCmd(h Host) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "ssl DOMAIN",
		Short:   "DOMAIN [--www]   free HTTPS certificate (Let's Encrypt)",
		GroupID: groupApps,
		Args:    cobra.ExactArgs(1),
	}
	www := cmd.Flags().Bool("www", false, "also include www.DOMAIN")
	cmd.Flags().Bool("dry-run", false, "preview changes without modifying the system")
	cmd.RunE = cliRun(h, func(e *cliEnv, args []string) error {
		if _, err := e.loadInstalled(); err != nil {
			return err
		}
		return e.stack.Certbot().SSL(e.ctx, certbot.Options{
			Domain: args[0],
			WWW:    *www,
		})
	})
	return cmd
}
