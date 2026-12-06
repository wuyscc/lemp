package cli

import (
	"fmt"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"
)

func newPHPCmd() *cobra.Command {
	root := &cobra.Command{
		Use:     "php",
		Short:   "show | set KEY=VALUE...   change PHP settings",
		GroupID: groupSetup,
	}

	show := &cobra.Command{
		Use:   "show",
		Short: "show current PHP settings",
		Args:  cobra.NoArgs,
	}
	showVer := show.Flags().String("php", "", "PHP version (default: installed PHP)")
	show.RunE = cliRun(func(e *cliEnv, _ []string) error {
		if _, err := e.loadInstalled(); err != nil {
			return err
		}
		ver := *showVer
		if ver == "" {
			ver = e.stack.DefaultPHP()
		}
		if ver == "" {
			return fmt.Errorf("no PHP version installed")
		}
		rows := e.stack.PHPCfg().Show(ver)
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
	set.RunE = cliRun(func(e *cliEnv, args []string) error {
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

	root.AddCommand(show, set)
	return root
}
