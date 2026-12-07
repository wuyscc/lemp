package cli

import (
	"fmt"
	"path/filepath"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"meow/internal/core/stack/php"
	"meow/internal/core/state"
)

func newPHPCmd(h Host) *cobra.Command {
	root := &cobra.Command{
		Use:     "php",
		Short:   "list | install | remove | default | show | set | ext   manage PHP versions, settings and extensions",
		GroupID: groupSetup,
	}

	show := &cobra.Command{
		Use:   "show",
		Short: "show current PHP settings",
		Args:  cobra.NoArgs,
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
		Short: "change PHP settings (kept across 'meow tune')",
		Args:  cobra.MinimumNArgs(1),
	}
	setVer := set.Flags().String("php", "", "PHP version (default: installed PHP)")
	set.RunE = cliRun(h, func(e *cliEnv, args []string) error {
		if _, err := e.loadInstalled(); err != nil {
			return err
		}
		ver := *setVer
		if ver == "" {
			ver = e.stack.DefaultPHP()
		}
		if ver == "" {
			return fmt.Errorf("no PHP version installed")
		}
		kv := make(map[string]string, len(args))
		for _, a := range args {
			k, v, ok := strings.Cut(a, "=")
			if !ok || k == "" {
				return formatKVError(a)
			}
			kv[k] = v
		}
		return e.stack.PHPCfg().Set(e.ctx, ver, kv)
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

func resolveInstalledPHP(e *cliEnv, ver string) (string, error) {
	if ver == "" {
		ver = e.stack.DefaultPHP()
	}
	if ver == "" {
		return "", fmt.Errorf("no PHP version installed")
	}
	if !e.stack.HasPHP(ver) {
		return "", fmt.Errorf("PHP %s is not installed", ver)
	}
	return ver, nil
}

func newPHPListCmd(h Host) *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "list installed PHP versions",
		Args:  cobra.NoArgs,
		RunE: cliRun(h, func(e *cliEnv, _ []string) error {
			env, err := e.loadInstalled()
			if err != nil {
				return err
			}
			def := e.stack.DefaultPHP()
			w := tabwriter.NewWriter(e.out, 0, 4, 2, ' ', 0)
			fmt.Fprintln(w, "VERSION\tSERVICE\tSTATUS\tDEFAULT")
			for _, p := range env.PHP {
				status := "inactive"
				if e.stack.Svc.Active(e.ctx, p.FPMService) {
					status = "active"
				}
				mark := ""
				if p.Ver == def {
					mark = "*"
				}
				fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", p.Ver, p.FPMService, status, mark)
			}
			return w.Flush()
		}),
	}
}

func newPHPInstallCmd(h Host) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "install VERSION",
		Short: "install an additional PHP version",
		Args:  cobra.ExactArgs(1),
		RunE: cliRun(h, func(e *cliEnv, args []string) error {
			ver := args[0]
			if !php.ValidVersion(ver) {
				return fmt.Errorf("bad PHP version: %s (expected like 8.3)", ver)
			}
			env, err := e.loadInstalled()
			if err != nil {
				return err
			}
			if e.stack.HasPHP(ver) {
				return fmt.Errorf("PHP %s is already installed", ver)
			}
			if err := e.stack.PHPInstaller().Install(e.ctx, ver); err != nil {
				return err
			}
			if e.dry {
				return nil
			}
			d := e.stack.Distro
			entry := state.PHP{
				Ver:        ver,
				FPMService: d.PHPFPMService(ver),
				FPMBin:     d.PHPFPMBin(ver),
				PoolDir:    filepath.Dir(d.PHPPoolFile(ver)),
				IniDir:     d.PHPIniDir(ver),
				SockDir:    filepath.Dir(d.PHPSock(ver)),
			}
			phps := append(append([]state.PHP{}, env.PHP...), entry)
			if err := e.state.UpdatePHP(env, phps); err != nil {
				return err
			}
			if loaded, err := e.state.LoadEnv(); err == nil {
				e.stack.Env = loaded
			}
			return e.tunePHPOnly()
		}),
	}
	cmd.Flags().Bool("dry-run", false, "preview changes without modifying the system")
	return cmd
}

func newPHPRemoveCmd(h Host) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "remove VERSION",
		Short: "remove an installed PHP version",
		Args:  cobra.ExactArgs(1),
	}
	force := cmd.Flags().Bool("force", false, "remove even if sites still reference this PHP version")
	cmd.Flags().Bool("dry-run", false, "preview changes without modifying the system")
	cmd.RunE = cliRun(h, func(e *cliEnv, args []string) error {
		ver := args[0]
		env, err := e.loadInstalled()
		if err != nil {
			return err
		}
		if !e.stack.HasPHP(ver) {
			return fmt.Errorf("PHP %s is not installed", ver)
		}
		if len(env.PHP) <= 1 {
			return fmt.Errorf("cannot remove PHP %s: it is the only installed PHP version", ver)
		}
		if !*force {
			sites, err := e.stack.Site().List()
			if err != nil {
				return err
			}
			var usedBy []string
			for _, s := range sites {
				if s.PHP == ver {
					usedBy = append(usedBy, s.Domain)
				}
			}
			if len(usedBy) > 0 {
				return fmt.Errorf("PHP %s is in use by site(s): %s (use --force to remove anyway)", ver, strings.Join(usedBy, ", "))
			}
		}
		if err := e.stack.PHPInstaller().Remove(e.ctx, ver); err != nil {
			return err
		}
		if e.dry {
			return nil
		}
		remaining := make([]state.PHP, 0, len(env.PHP)-1)
		for _, p := range env.PHP {
			if p.Ver != ver {
				remaining = append(remaining, p)
			}
		}
		return e.state.UpdatePHP(env, remaining)
	})
	return cmd
}

func newPHPDefaultCmd(h Host) *cobra.Command {
	return &cobra.Command{
		Use:   "default VERSION",
		Short: "set the default PHP version",
		Args:  cobra.ExactArgs(1),
		RunE: cliRun(h, func(e *cliEnv, args []string) error {
			ver := args[0]
			env, err := e.loadInstalled()
			if err != nil {
				return err
			}
			if !e.stack.HasPHP(ver) {
				return fmt.Errorf("PHP %s is not installed", ver)
			}
			reordered := make([]state.PHP, 0, len(env.PHP))
			reordered = append(reordered, e.stack.PHPInfo(ver))
			for _, p := range env.PHP {
				if p.Ver != ver {
					reordered = append(reordered, p)
				}
			}
			if err := e.state.UpdatePHP(env, reordered); err != nil {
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
		Short: "list | add | remove   manage PHP extensions",
	}

	list := &cobra.Command{
		Use:   "list",
		Short: "list loaded PHP extensions",
		Args:  cobra.NoArgs,
	}
	listVer := list.Flags().String("php", "", "PHP version (default: default PHP)")
	list.RunE = cliRun(h, func(e *cliEnv, _ []string) error {
		if _, err := e.loadInstalled(); err != nil {
			return err
		}
		ver, err := resolveInstalledPHP(e, *listVer)
		if err != nil {
			return err
		}
		mods, err := e.stack.PHPInstaller().ListExt(e.ctx, ver)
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
		Args:  cobra.MinimumNArgs(1),
	}
	addVer := add.Flags().String("php", "", "PHP version (default: default PHP)")
	add.Flags().Bool("dry-run", false, "preview changes without modifying the system")
	add.RunE = cliRun(h, func(e *cliEnv, args []string) error {
		if _, err := e.loadInstalled(); err != nil {
			return err
		}
		ver, err := resolveInstalledPHP(e, *addVer)
		if err != nil {
			return err
		}
		return e.stack.PHPInstaller().AddExt(e.ctx, ver, args)
	})

	remove := &cobra.Command{
		Use:   "remove EXT...",
		Short: "remove PHP extensions",
		Args:  cobra.MinimumNArgs(1),
	}
	removeVer := remove.Flags().String("php", "", "PHP version (default: default PHP)")
	remove.Flags().Bool("dry-run", false, "preview changes without modifying the system")
	remove.RunE = cliRun(h, func(e *cliEnv, args []string) error {
		if _, err := e.loadInstalled(); err != nil {
			return err
		}
		ver, err := resolveInstalledPHP(e, *removeVer)
		if err != nil {
			return err
		}
		return e.stack.PHPInstaller().RemoveExt(e.ctx, ver, args)
	})

	extCmd.AddCommand(list, add, remove)
	return extCmd
}
