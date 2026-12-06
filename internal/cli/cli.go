// Package cli implements the meow command line on top of cobra.
package cli

import (
	"fmt"
	"io"
	"os"

	"github.com/spf13/cobra"

	"meow/internal/core/ui"
	"meow/internal/core/update"
)

// Version is set at build time with -ldflags "-X meow/internal/cli.Version=...".
var Version = "dev"

const (
	groupSetup = "setup"
	groupSites = "sites"
	groupApps  = "apps"
	groupInfo  = "info"
)

// NewRoot builds the command tree. Output goes to stdout/stderr; cobra's own error
// and usage printing is silenced so Run decides what reaches which stream.
func NewRoot(stdout, stderr io.Writer) *cobra.Command {
	root := &cobra.Command{
		Use:           "meow",
		Short:         "meow - LEMP stack manager (Ubuntu, Debian, Rocky/Alma)",
		Version:       Version,
		SilenceErrors: true,
		SilenceUsage:  true,
		Args: func(cmd *cobra.Command, args []string) error {
			if len(args) > 0 {
				return fmt.Errorf("unknown command %q for %q", args[0], cmd.CommandPath())
			}
			return nil
		},
		RunE: cliRun(func(e *cliEnv, _ []string) error {
			if _, err := os.Stat(e.state.File()); err == nil {
				return e.runStatus()
			}
			return e.runWelcome()
		}),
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

	root.AddCommand(
		newInstallCmd(),
		newTuneCmd(),
		newPHPCmd(),
		newSiteCmd(),
		newPMACmd(),
		newComposerCmd(),
		newWPCmd(),
		newLaravelCmd(),
		newSSLCmd(),
		newPanelCmd(),
		newDBCmd(),
		newSecretCmd(),
		newVersionsCmd(),
		newUpdateCmd(),
		newVerifyCmd(),
		newStatusCmd(),
	)

	root.AddCommand(&cobra.Command{
		Use:     "version",
		Short:   "print the installed version",
		GroupID: groupInfo,
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if geteuid() == 0 {
				migUI := ui.New(ui.Options{Out: cmd.ErrOrStderr(), Err: cmd.ErrOrStderr()})
				if _, err := update.MigrateServer(cmdCtx(cmd), update.MigrateOptions{UI: migUI}); err != nil {
					return err
				}
			}
			fmt.Fprintf(cmd.OutOrStdout(), "meow %s\n", Version)
			return nil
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
