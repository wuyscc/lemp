package cli

import (
	"fmt"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"meow/internal/core/stack/site"
)

func newSiteCmd(h Host) *cobra.Command {
	root := &cobra.Command{
		Use:     "site",
		Short:   "add | list | remove | fix | root",
		GroupID: groupSites,
	}
	root.PersistentFlags().Bool("dry-run", false, "preview changes without modifying the system")

	add := &cobra.Command{
		Use:   "add DOMAIN",
		Short: "create a site and nginx vhost",
		Args:  cobra.ExactArgs(1),
	}
	typ := add.Flags().String("type", "php", "site type: php, static, wordpress, or laravel")
	phpVer := add.Flags().String("php", "", "PHP version (default: installed PHP)")
	withDB := add.Flags().Bool("db", false, "create a database and user for the site")
	withPMA := add.Flags().Bool("pma", false, "attach phpMyAdmin at /pma")
	rootPath := add.Flags().String("root", "", "site base directory (default: sites root / DOMAIN)")
	isolated := add.Flags().Bool("isolated", false, "run the site as its own user with its files under /meow/DOMAIN")
	siteUser := add.Flags().String("user", "", "account of an --isolated site (default: s_DOMAIN)")
	add.RunE = cliRun(h, func(e *cliEnv, args []string) error {
		if _, err := e.loadInstalled(); err != nil {
			return err
		}
		_, err := e.stack.Site().Add(e.ctx, site.AddOptions{
			Domain: args[0],
			Type:   *typ,
			PHP:    *phpVer,
			Root:   *rootPath,
			DB:     *withDB,
			PMA:    *withPMA,

			Isolated: *isolated,
			User:     *siteUser,
		})
		return err
	})

	list := &cobra.Command{
		Use:   "list",
		Short: "list configured sites",
		Args:  cobra.NoArgs,
		RunE: cliRun(h, func(e *cliEnv, _ []string) error {
			if _, err := e.loadInstalled(); err != nil {
				return err
			}
			entries, err := e.stack.Site().List()
			if err != nil {
				return err
			}
			w := tabwriter.NewWriter(e.out, 0, 4, 2, ' ', 0)
			fmt.Fprintln(w, "DOMAIN\tTYPE\tPHP\tROOT")
			for _, s := range entries {
				phpCol := s.PHP
				if phpCol == "" {
					phpCol = "-"
				}
				fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", s.Domain, s.Type, phpCol, s.Root)
			}
			return w.Flush()
		}),
	}

	remove := &cobra.Command{
		Use:   "remove DOMAIN",
		Short: "remove a site",
		Args:  cobra.ExactArgs(1),
		RunE: cliRun(h, func(e *cliEnv, args []string) error {
			if _, err := e.loadInstalled(); err != nil {
				return err
			}
			return e.stack.Site().Remove(e.ctx, args[0], site.RemoveOptions{
				Confirm: func(d string) (bool, error) {
					return e.prompter.AskYN("REMOVE", fmt.Sprintf("Remove the nginx site %s? (files and databases are kept)", d), false)
				},
			})
		}),
	}

	fix := &cobra.Command{
		Use:   "fix [DOMAIN]",
		Short: "reset owner and permissions of one site or all sites",
		Args:  cobra.MaximumNArgs(1),
		RunE: cliRun(h, func(e *cliEnv, args []string) error {
			if _, err := e.loadInstalled(); err != nil {
				return err
			}
			domain := ""
			if len(args) == 1 {
				domain = args[0]
			}
			return e.stack.Site().Fix(e.ctx, domain, site.FixOptions{
				Confirm: func(todo []site.Entry) (bool, error) {
					return e.prompter.AskYN("FIX", fmt.Sprintf("Reset ownership and permissions on %d site(s)? Files become 640, directories 750.", len(todo)), true)
				},
			})
		}),
	}

	siteRoot := &cobra.Command{
		Use:   "root [PATH]",
		Short: "show or set the default sites root directory",
		Args:  cobra.MaximumNArgs(1),
		RunE: cliRun(h, func(e *cliEnv, args []string) error {
			if _, err := e.loadInstalled(); err != nil {
				return err
			}
			mgr := e.stack.Site()
			if len(args) == 0 {
				fmt.Fprintln(e.out, mgr.GetRoot())
				return nil
			}
			return mgr.SetRoot(e.ctx, args[0])
		}),
	}

	root.AddCommand(add, list, remove, fix, siteRoot)
	return root
}
