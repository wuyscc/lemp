package cli

import (
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"meow/internal/core/stack/certbot"
	"meow/internal/core/stack/db"
	"meow/internal/core/stack/site"
	"meow/internal/core/ui"
)

func newPMACmd(h Host) *cobra.Command {
	root := &cobra.Command{
		Use:     "pma",
		Short:   "manage phpMyAdmin on its own domain",
		GroupID: groupApps,
	}
	root.PersistentFlags().Bool("dry-run", false, "preview changes without modifying the system")

	install := &cobra.Command{
		Use:   "install",
		Short: "install phpMyAdmin on its own domain",
		Long: `Download and verify phpMyAdmin, then serve it on its own domain through nginx
with its own PHP-FPM pool, behind a generated basic-auth login stored in the
credentials store. It asks for the domain when --domain is not set. Run it with
sudo.`,
		Example: `  meow pma install --domain pma.example.com
  meow pma install --domain pma.example.com --dry-run`,
		Args: cobra.NoArgs,
	}
	domain := install.Flags().String("domain", "", "domain for phpMyAdmin")
	install.RunE = cliRun(h, func(e *cliEnv, _ []string) error {
		if _, err := e.loadInstalled(); err != nil {
			return err
		}
		d := *domain
		if d == "" {
			raw, err := e.prompter.AskQuestion(ui.Question{
				Name: "PMA_DOMAIN",
				Text: "Domain for phpMyAdmin",
				Validate: func(s string) error {
					if !site.ValidDomain(strings.ToLower(strings.TrimSpace(s))) {
						return fmt.Errorf("enter a valid domain, such as pma.example.com")
					}
					return nil
				},
			})
			if err != nil {
				return err
			}
			d = raw
		}
		return e.stack.PMA().Install(e.ctx, d)
	})

	remove := &cobra.Command{
		Use:   "remove",
		Short: "remove phpMyAdmin",
		Long:  "Remove phpMyAdmin's nginx site, PHP-FPM pool, login file and files after you confirm. Run it with sudo.",
		Example: `  meow pma remove --dry-run
  meow pma remove`,
		Args: cobra.NoArgs,
		RunE: cliRun(h, func(e *cliEnv, _ []string) error {
			if _, err := e.loadInstalled(); err != nil {
				return err
			}
			return e.stack.PMA().Remove(e.ctx)
		}),
	}

	root.AddCommand(install, remove)
	return root
}

func newComposerCmd(h Host) *cobra.Command {
	root := &cobra.Command{
		Use:     "composer",
		Short:   "install Composer, the PHP package manager",
		GroupID: groupApps,
	}
	root.PersistentFlags().Bool("dry-run", false, "preview changes without modifying the system")

	root.AddCommand(&cobra.Command{
		Use:   "install",
		Short: "install Composer",
		Long: `Download the Composer installer, check its signature and install Composer to
/usr/local/bin/composer. It keeps an existing Composer. Run it with sudo.`,
		Example: `  meow composer install`,
		Args:    cobra.NoArgs,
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
		Short:   "create WordPress sites",
		GroupID: groupApps,
	}
	root.PersistentFlags().Bool("dry-run", false, "preview changes without modifying the system")

	install := &cobra.Command{
		Use:   "install DOMAIN",
		Short: "install a new WordPress site",
		Long: `Create DOMAIN as a site with its own database, download and verify WordPress
and wp-cli, and write wp-config.php. It offers to create the WordPress admin
account unless MEOW_WP_ADMIN_USER is set. Run it with sudo.`,
		Example: `  meow wp install blog.example.com
  meow wp install blog.example.com --php 8.3`,
		Args: cobra.ExactArgs(1),
	}
	phpVer := install.Flags().String("php", "", "PHP version (default: installed PHP)")
	siteUser := install.Flags().String("user", "", "system user (default: generated)")
	dbName := install.Flags().String("db-name", "", "database name (default: generated)")
	dbUser := install.Flags().String("db-user", "", "database login (default: generated)")
	install.RunE = cliRun(h, func(e *cliEnv, args []string) error {
		if _, err := e.loadInstalled(); err != nil {
			return err
		}
		ver := flagOrEnv(install, "php", "MEOW_PHP_VERSION", e.stack.DefaultPHP(), e.getenv)
		_ = phpVer
		_, err := e.stack.WP().Install(e.ctx, site.AddOptions{
			Domain:  args[0],
			PHP:     ver,
			User:    *siteUser,
			DBNames: db.SiteOptions{Name: *dbName, User: *dbUser},
		})
		return err
	})
	root.AddCommand(install)
	return root
}

func newLaravelCmd(h Host) *cobra.Command {
	root := &cobra.Command{
		Use:     "laravel",
		Short:   "create Laravel sites",
		GroupID: groupApps,
	}
	root.PersistentFlags().Bool("dry-run", false, "preview changes without modifying the system")

	newCmd := &cobra.Command{
		Use:   "new DOMAIN",
		Short: "create a new Laravel site",
		Long: `Create DOMAIN as a site, install Composer if needed and create a new Laravel
project in it, served from its public/ folder. Pass --db to also create a
database and write its login to .env. Run it with sudo.`,
		Example: `  meow laravel new app.example.com
  meow laravel new app.example.com --db --php 8.3`,
		Args: cobra.ExactArgs(1),
	}
	phpVer := newCmd.Flags().String("php", "", "PHP version (default: installed PHP)")
	withDB := newCmd.Flags().Bool("db", false, "create a database and user for the site")
	siteUser := newCmd.Flags().String("user", "", "system user (default: generated)")
	dbName := newCmd.Flags().String("db-name", "", "database name (default: generated)")
	dbUser := newCmd.Flags().String("db-user", "", "database login (default: generated)")
	newCmd.RunE = cliRun(h, func(e *cliEnv, args []string) error {
		if _, err := e.loadInstalled(); err != nil {
			return err
		}
		ver := flagOrEnv(newCmd, "php", "MEOW_PHP_VERSION", e.stack.DefaultPHP(), e.getenv)
		_ = phpVer
		_, err := e.stack.Laravel().New(e.ctx, site.AddOptions{
			Domain:  args[0],
			PHP:     ver,
			DB:      *withDB,
			User:    *siteUser,
			DBNames: db.SiteOptions{Name: *dbName, User: *dbUser},
		})
		return err
	})
	root.AddCommand(newCmd)
	return root
}

func newSSLCmd(h Host) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "ssl DOMAIN",
		Short: "get a free HTTPS certificate from Let's Encrypt",
		Long: `Request a Let's Encrypt certificate for DOMAIN with certbot, switch its nginx
site to HTTPS and turn on automatic renewal. DOMAIN must already point at
this server. Run it with sudo.`,
		Example: `  meow ssl example.com
  meow ssl example.com --www`,
		GroupID: groupApps,
		Args:    cobra.ExactArgs(1),
	}
	www := cmd.Flags().Bool("www", false, "also include www.DOMAIN (default: when the site names it and it resolves)")
	cmd.Flags().Bool("dry-run", false, "preview changes without modifying the system")
	cmd.RunE = cliRun(h, func(e *cliEnv, args []string) error {
		if _, err := e.loadInstalled(); err != nil {
			return err
		}
		opts := certbot.Options{Domain: args[0]}
		if cmd.Flags().Changed("www") {
			opts.WWW = www
		}
		return e.stack.Certbot().SSL(e.ctx, opts)
	})
	return cmd
}
