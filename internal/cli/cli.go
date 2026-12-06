// Package cli implements the meow command line on top of cobra.
package cli

import (
	"fmt"
	"io"

	"github.com/spf13/cobra"
)

// Version is set at build time with -ldflags "-X meow/internal/cli.Version=...".
var Version = "dev"

const (
	groupSetup = "setup"
	groupSites = "sites"
	groupApps  = "apps"
	groupInfo  = "info"
)

// stub describes a command that exists in the bash CLI and is ported in a later milestone.
type stub struct{ use, short, group string }

var stubs = []stub{
	{"install", "install nginx, a database (MariaDB or MySQL) and PHP-FPM", groupSetup},
	{"tune", "size DB, PHP-FPM and nginx for this server's RAM/CPU", groupSetup},
	{"php", "show | set KEY=VALUE...   change PHP settings", groupSetup},
	{"site", "add | list | remove | fix | root", groupSites},
	{"pma", "install | remove | attach DOMAIN", groupApps},
	{"composer", "install", groupApps},
	{"wp", "install DOMAIN", groupApps},
	{"laravel", "new DOMAIN", groupApps},
	{"ssl", "DOMAIN   free HTTPS certificate (Let's Encrypt)", groupApps},
	{"panel", "install | remove | passwd", groupApps},
	{"versions", "list installable versions with LTS/EOL status", groupInfo},
	{"update", "fetch the latest meow-lemp", groupInfo},
	{"verify", "check installed files against manifest.txt", groupInfo},
	{"status", "OS, services, sites and extras", groupInfo},
}

// NewRoot builds the command tree. Output goes to stdout/stderr; cobra's own error
// and usage printing is silenced so Run decides what reaches which stream.
func NewRoot(stdout, stderr io.Writer) *cobra.Command {
	root := &cobra.Command{
		Use:           "meow",
		Short:         "meow - LEMP stack manager (Ubuntu, Debian, Rocky/Alma)",
		Version:       Version,
		SilenceErrors: true,
		SilenceUsage:  true,
	}
	root.SetOut(stdout)
	root.SetErr(stderr)
	root.SetVersionTemplate("meow {{.Version}}\n")
	root.CompletionOptions.DisableDefaultCmd = true
	root.AddGroup(
		&cobra.Group{ID: groupSetup, Title: "Setup"},
		&cobra.Group{ID: groupSites, Title: "Sites"},
		&cobra.Group{ID: groupApps, Title: "Apps"},
		&cobra.Group{ID: groupDB, Title: "Databases"},
		&cobra.Group{ID: groupInfo, Title: "Info"},
	)
	for _, s := range stubs {
		name := s.use
		root.AddCommand(&cobra.Command{
			Use:     name,
			Short:   s.short,
			GroupID: s.group,
			Args:    cobra.ArbitraryArgs,
			RunE: func(*cobra.Command, []string) error {
				return fmt.Errorf("%s: not yet implemented in this build", name)
			},
		})
	}
	root.AddCommand(newDBCmd())
	root.AddCommand(&cobra.Command{
		Use:     "version",
		Short:   "print the installed version",
		GroupID: groupInfo,
		Args:    cobra.NoArgs,
		Run: func(cmd *cobra.Command, _ []string) {
			fmt.Fprintf(cmd.OutOrStdout(), "meow %s\n", Version)
		},
	})
	return root
}

// Run executes the CLI with args (excluding the program name) and returns the exit code.
// Errors print "meow: <error>" to stderr; an unknown command also prints the usage there.
func Run(args []string, stdout, stderr io.Writer) int {
	root := NewRoot(stdout, stderr)
	root.SetArgs(args)
	if args == nil {
		root.SetArgs([]string{})
	}
	cmd, err := root.ExecuteC()
	if err == nil {
		return 0
	}
	fmt.Fprintf(stderr, "meow: %v\n", err)
	if cmd == root { // unknown command or bad root flag: show how to use it
		fmt.Fprint(stderr, root.UsageString())
	}
	return 1
}
