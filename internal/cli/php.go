package cli

import (
	"fmt"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"meow/internal/core/stack"
	"meow/internal/core/stack/php"
)

type phpListRowJSON struct {
	Version string `json:"version"`
	Service string `json:"service"`
	Active  bool   `json:"active"`
	Default bool   `json:"default"`
}

func newPHPCmd(h Host) *cobra.Command {
	root := &cobra.Command{
		Use:     "php",
		Short:   "manage PHP versions, settings and extensions",
		GroupID: groupSetup,
	}

	show := &cobra.Command{
		Use:   "show",
		Short: "show current PHP settings",
		Long:  "Print the settings that 'meow php set' manages and their current values for the default PHP version, or the one in --php.",
		Example: `  meow php show
  meow php show --php 8.3`,
		Args: cobra.NoArgs,
	}
	showVer := show.Flags().String("php", "", "PHP version (default: installed PHP)")
	show.RunE = cliRun(h, func(e *cliEnv, _ []string) error {
		if _, err := e.loadInstalled(); err != nil {
			return err
		}
		rows, err := e.stack.PHPShow(*showVer)
		if err != nil {
			return err
		}
		w := tabwriter.NewWriter(e.out, 0, 4, 2, ' ', 0)
		for _, r := range rows {
			fmt.Fprintf(w, "%s\t%s\n", r.Key, r.Value)
		}
		return w.Flush()
	})

	// php set intentionally does NOT offer --dry-run.
	set := &cobra.Command{
		Use:   "set KEY=VALUE...",
		Short: "change PHP settings, kept across 'meow tune'",
		Long: `Write one or more KEY=VALUE settings to the php.ini of the default PHP version,
or the one in --php, and reload PHP-FPM; upload and timeout limits update nginx
too. Run it with sudo.

Keys: ` + strings.Join(php.CfgKeys, " "),
		Example: `  meow php set memory_limit=512M
  meow php set upload_max_filesize=128M post_max_size=140M
  meow php set --php 8.3 date.timezone=Europe/Berlin`,
		Args: cobra.MinimumNArgs(1),
	}
	setVer := set.Flags().String("php", "", "PHP version (default: installed PHP)")
	set.RunE = cliRun(h, func(e *cliEnv, args []string) error {
		if _, err := e.loadInstalled(); err != nil {
			return err
		}
		kv := make(map[string]string, len(args))
		for _, a := range args {
			k, v, ok := strings.Cut(a, "=")
			if !ok || k == "" {
				return formatKVError(a)
			}
			kv[k] = v
		}
		return e.stack.SetPHPConfig(e.ctx, *setVer, kv)
	})

	root.AddCommand(
		show,
		set,
		newPHPListCmd(h),
		newPHPInstallCmd(h),
		newPHPRemoveCmd(h),
		newPHPDefaultCmd(h),
		newPHPExtCmd(h),
	)
	return root
}

func newPHPListCmd(h Host) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "list",
		Short: "list installed PHP versions",
		Long:  "Print each installed PHP version with its PHP-FPM service, whether it is running, and which one is the default.",
		Example: `  meow php list
  meow php list --json`,
		Args: cobra.NoArgs,
	}
	jsonOut := cmd.Flags().Bool("json", false, "output as JSON")
	cmd.RunE = cliRun(h, func(e *cliEnv, _ []string) error {
		if _, err := e.loadInstalled(); err != nil {
			return err
		}
		rows, err := e.stack.ListPHP(e.ctx)
		if err != nil {
			return err
		}
		if *jsonOut {
			out := make([]phpListRowJSON, 0, len(rows))
			for _, p := range rows {
				out = append(out, phpListRowJSON{
					Version: p.Ver,
					Service: p.FPMService,
					Active:  p.Active,
					Default: p.Default,
				})
			}
			return writeJSON(e.out, out)
		}
		w := tabwriter.NewWriter(e.out, 0, 4, 2, ' ', 0)
		fmt.Fprintln(w, "VERSION\tSERVICE\tSTATUS\tDEFAULT")
		for _, p := range rows {
			status := "inactive"
			if p.Active {
				status = "active"
			}
			mark := ""
			if p.Default {
				mark = "*"
			}
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", p.Ver, p.FPMService, status, mark)
		}
		return w.Flush()
	})
	return cmd
}

func newPHPInstallCmd(h Host) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "install VERSION",
		Short: "install an additional PHP version",
		Long: `Install PHP VERSION with PHP-FPM next to the versions you have, then tune
PHP-FPM for this server. Set MEOW_ALLOW_EOL=1 to allow a version past its end
of life. Run it with sudo.`,
		Example: `  meow php install 8.3
  meow php install 8.4 --dry-run`,
		Args: cobra.ExactArgs(1),
		RunE: cliRun(h, func(e *cliEnv, args []string) error {
			ver := args[0]
			if !php.ValidVersion(ver) {
				return fmt.Errorf("bad PHP version: %s (expected like 8.3)", ver)
			}
			if _, err := e.loadInstalled(); err != nil {
				return err
			}
			return e.stack.InstallPHP(e.ctx, ver, stack.PHPInstallOptions{
				TuneRole: e.getenv("MEOW_ROLE"), DryRun: e.dry, AllowEOL: e.getenv("MEOW_ALLOW_EOL") == "1",
			})
		}),
	}
	cmd.Flags().Bool("dry-run", false, "preview changes without modifying the system")
	return cmd
}

func newPHPRemoveCmd(h Host) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "remove VERSION",
		Short: "remove an installed PHP version",
		Long: `Remove PHP VERSION and its packages. It refuses the only installed version,
and a version that sites still use unless you pass --force. Run it with sudo.`,
		Example: `  meow php remove 8.2 --dry-run
  meow php remove 8.2`,
		Args: cobra.ExactArgs(1),
	}
	force := cmd.Flags().Bool("force", false, "remove even if sites still reference this PHP version")
	cmd.Flags().Bool("dry-run", false, "preview changes without modifying the system")
	cmd.RunE = cliRun(h, func(e *cliEnv, args []string) error {
		if _, err := e.loadInstalled(); err != nil {
			return err
		}
		return e.stack.RemovePHP(e.ctx, args[0], *force, e.dry)
	})
	return cmd
}

func newPHPDefaultCmd(h Host) *cobra.Command {
	return &cobra.Command{
		Use:     "default VERSION",
		Short:   "set the default PHP version",
		Long:    "Make VERSION the PHP version that new sites, Composer and other commands use when you do not pick one. Existing sites keep their version. Run it with sudo.",
		Example: "  meow php default 8.3",
		Args:    cobra.ExactArgs(1),
		RunE: cliRun(h, func(e *cliEnv, args []string) error {
			ver := args[0]
			if _, err := e.loadInstalled(); err != nil {
				return err
			}
			if err := e.stack.SetDefaultPHP(ver); err != nil {
				return err
			}
			e.ui.OK("Default PHP version set to %s", ver)
			return nil
		}),
	}
}

func newPHPExtCmd(h Host) *cobra.Command {
	extCmd := &cobra.Command{
		Use:   "ext",
		Short: "list, add and remove PHP extensions",
	}

	list := &cobra.Command{
		Use:   "list",
		Short: "list loaded PHP extensions",
		Long:  "Print the extensions loaded by the default PHP version, or the one in --php.",
		Example: `  meow php ext list
  meow php ext list --php 8.3`,
		Args: cobra.NoArgs,
	}
	listVer := list.Flags().String("php", "", "PHP version (default: default PHP)")
	list.RunE = cliRun(h, func(e *cliEnv, _ []string) error {
		if _, err := e.loadInstalled(); err != nil {
			return err
		}
		mods, err := e.stack.ListPHPExt(e.ctx, *listVer)
		if err != nil {
			return err
		}
		for _, m := range mods {
			fmt.Fprintln(e.out, m)
		}
		return nil
	})

	add := &cobra.Command{
		Use:   "add EXT...",
		Short: "install PHP extensions",
		Long: `Install the packages for one or more extensions on the default PHP version,
or the one in --php, and restart PHP-FPM. Pass --package with one exact
repository package name instead. Run it with sudo.`,
		Example: `  meow php ext add redis imagick
  meow php ext add intl --php 8.3`,
		Args: cobra.MinimumNArgs(1),
	}
	addVer := add.Flags().String("php", "", "PHP version (default: default PHP)")
	addExact := add.Flags().Bool("package", false, "use the exact repository package name")
	add.Flags().Bool("dry-run", false, "preview changes without modifying the system")
	add.RunE = cliRun(h, func(e *cliEnv, args []string) error {
		if _, err := e.loadInstalled(); err != nil {
			return err
		}
		if *addExact {
			if len(args) != 1 {
				return fmt.Errorf("--package requires exactly one package name")
			}
			return e.stack.ChangePHPPackage(e.ctx, *addVer, args[0], false)
		}
		return e.stack.AddPHPExt(e.ctx, *addVer, args)
	})

	remove := &cobra.Command{
		Use:   "remove EXT...",
		Short: "remove PHP extensions",
		Long: `Remove the packages for one or more extensions from the default PHP version,
or the one in --php, and restart PHP-FPM. Pass --package with one exact
repository package name instead. Run it with sudo.`,
		Example: `  meow php ext remove imagick
  meow php ext remove redis --php 8.3`,
		Args: cobra.MinimumNArgs(1),
	}
	removeVer := remove.Flags().String("php", "", "PHP version (default: default PHP)")
	removeExact := remove.Flags().Bool("package", false, "use the exact repository package name")
	remove.Flags().Bool("dry-run", false, "preview changes without modifying the system")
	remove.RunE = cliRun(h, func(e *cliEnv, args []string) error {
		if _, err := e.loadInstalled(); err != nil {
			return err
		}
		if *removeExact {
			if len(args) != 1 {
				return fmt.Errorf("--package requires exactly one package name")
			}
			return e.stack.ChangePHPPackage(e.ctx, *removeVer, args[0], true)
		}
		return e.stack.RemovePHPExt(e.ctx, *removeVer, args)
	})

	extCmd.AddCommand(list, add, remove)
	return extCmd
}
