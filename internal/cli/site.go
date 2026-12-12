package cli

import (
	"cmp"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"meow/internal/core/stack/db"
	"meow/internal/core/stack/site"
)

func newSiteCmd(h Host) *cobra.Command {
	root := &cobra.Command{
		Use:     "site",
		Short:   "create, list and remove sites",
		GroupID: groupSites,
	}
	root.PersistentFlags().Bool("dry-run", false, "preview changes without modifying the system")

	add := &cobra.Command{
		Use:   "add DOMAIN",
		Short: "create a site and nginx vhost",
		Long: `Create DOMAIN with its own system user, site folder, PHP-FPM pool and nginx
vhost, then reload nginx and PHP-FPM. Pass --db to also create a database and
user for it. The vhost serves DOMAIN only; pass --www to also answer on
www.DOMAIN. Run it with sudo; use --dry-run to see the
changes first.`,
		Example: `  meow site add example.com
  meow site add example.com --type static
  meow site add shop.example.com --php 8.3 --db
  meow site add example.com --no-www`,
		Args: cobra.ExactArgs(1),
	}
	typ := add.Flags().String("type", "php", "site type: php, static, wordpress, or laravel")
	phpVer := add.Flags().String("php", "", "PHP version (default: installed PHP)")
	withDB := add.Flags().Bool("db", false, "create a database and user for the site")
	siteUser := add.Flags().String("user", "", "system user (default: generated)")
	dbName := add.Flags().String("db-name", "", "database name (default: generated)")
	dbUser := add.Flags().String("db-user", "", "database login (default: generated)")
	withWWW := add.Flags().Bool("www", false, "also serve www.DOMAIN (default: off)")
	noWWW := add.Flags().Bool("no-www", false, "serve DOMAIN only, without www.DOMAIN (the default)")
	add.MarkFlagsMutuallyExclusive("www", "no-www")
	add.RunE = cliRun(h, func(e *cliEnv, args []string) error {
		if _, err := e.loadInstalled(); err != nil {
			return err
		}
		var www *bool
		switch {
		case *withWWW:
			www = withWWW
		case *noWWW:
			www = new(bool)
		default:
			www = new(bool) // www is opt-in
		}
		_, err := e.stack.Site().Add(e.ctx, site.AddOptions{
			Domain:  args[0],
			Type:    *typ,
			PHP:     *phpVer,
			DB:      *withDB,
			DBNames: db.SiteOptions{Name: *dbName, User: *dbUser},
			User:    *siteUser,
			WWW:     www,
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
			return printSites(e.out, entries)
		}),
	}

	var deleteFiles, deleteDB bool
	remove := &cobra.Command{
		Use:   "remove DOMAIN",
		Short: "remove a site and its nginx vhost",
		Long: `Remove the nginx vhost, PHP-FPM pool and system user of DOMAIN after you
confirm. The site folder stays on disk unless you pass --delete-files. The
database created with the site stays too unless you pass --delete-db, which
drops it and its user once the site is removed; if that drop fails, the site
stays removed and the database is left for 'meow db'. Run it with sudo.`,
		Example: `  meow site remove example.com
  meow site remove example.com --delete-files
  meow site remove example.com --delete-files --delete-db`,
		Args: cobra.ExactArgs(1),
		RunE: cliRun(h, func(e *cliEnv, args []string) error {
			if _, err := e.loadInstalled(); err != nil {
				return err
			}
			return e.stack.Site().Remove(e.ctx, args[0], site.RemoveOptions{
				DeleteFiles:    deleteFiles,
				DeleteDatabase: deleteDB,
				Confirm: func(d string) (bool, error) {
					prompt := fmt.Sprintf("Remove site %s and keep its files?", d)
					if deleteFiles {
						prompt = fmt.Sprintf("Remove site %s and permanently delete /meow/%s?", d, d)
					}
					if deleteDB {
						prompt = strings.TrimSuffix(prompt, "?") + ", and drop its database?"
					}
					return e.prompter.AskYN("REMOVE", prompt, false)
				},
			})
		}),
	}

	remove.Flags().BoolVar(&deleteFiles, "delete-files", false, "permanently delete the site folder")
	remove.Flags().BoolVar(&deleteDB, "delete-db", false, "also drop the database and user created with the site")
	fix := &cobra.Command{
		Use:   "fix [DOMAIN]",
		Short: "reset owner and permissions of one site or all sites",
		Long: `Give the files of DOMAIN, or of every site when you leave it out, back to the
site's user, with files set to 640 and folders to 750. Use it after copying
files in as root. Run it with sudo.`,
		Example: `  meow site fix example.com
  meow site fix`,
		Args: cobra.MaximumNArgs(1),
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

	root.AddCommand(add, list, remove, fix)
	return root
}

// printSites writes the site table.
func printSites(out io.Writer, entries []site.Entry) error {
	w := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	row := func(domain, typ, php, user, root string) {
		cols := []string{domain, typ, cmp.Or(php, "-"), cmp.Or(user, "-")}
		fmt.Fprintln(w, strings.Join(append(cols, root), "\t"))
	}
	row("DOMAIN", "TYPE", "PHP", "USER", "ROOT")
	for _, s := range entries {
		row(s.Domain, s.Type, s.PHP, s.User, s.Root)
	}
	return w.Flush()
}
