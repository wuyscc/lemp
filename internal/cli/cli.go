// Package cli implements the meow command line on top of cobra.
package cli

import (
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/charmbracelet/x/term"
	"github.com/spf13/cobra"

	"meow/internal/core/buildinfo"
	"meow/internal/core/hostlock"
	"meow/internal/core/stack/site"
	"meow/internal/core/ui"
	"meow/internal/core/update"
)

const (
	groupSetup = "setup"
	groupSites = "sites"
	groupApps  = "apps"
	groupInfo  = "info"
)

// NewRoot builds the command tree using the default host environment. Output
// goes to stdout/stderr; cobra's own error and usage printing is silenced so
// Run decides what reaches which stream.
func NewRoot(stdout, stderr io.Writer) *cobra.Command {
	return NewRootWith(stdout, stderr, currentDefaultHost())
}

// NewRootWith builds the command tree using the provided Host collaborators.
func NewRootWith(stdout, stderr io.Writer, host Host) *cobra.Command {
	h := host.withDefaults()
	root := &cobra.Command{
		Use:   "meow",
		Short: "set up and manage a LEMP web server",
		Long: `meow installs and manages nginx, MariaDB or MySQL, and PHP-FPM on Ubuntu,
Debian, Rocky Linux and AlmaLinux. Run it with no command to see server
status, or to start setup on a server that meow has not set up yet.`,
		Version:       buildinfo.Version,
		SilenceErrors: true,
		SilenceUsage:  true,
		PersistentPreRun: func(cmd *cobra.Command, args []string) {
			hostlock.SetProcessOp(commandOp(cmd, args))
		},
		Args: func(cmd *cobra.Command, args []string) error {
			if len(args) > 0 {
				return fmt.Errorf("unknown command %q for %q", args[0], cmd.CommandPath())
			}
			return nil
		},
		RunE: cliRun(h, func(e *cliEnv, _ []string) error {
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
		newInstallCmd(h),
		newTuneCmd(h),
		newPHPCmd(h),
		newServiceCmd(h),
		newSecurityCmd(h),
		newIsolationCmd(h),
		newSiteCmd(h),
		newPMACmd(h),
		newComposerCmd(h),
		newWPCmd(h),
		newLaravelCmd(h),
		newSSLCmd(h),
		newPanelCmd(h),
		newDBCmd(h),
		newSecretCmd(h),
		newVersionsCmd(h),
		newUpdateCmd(h),
		newPackagesCmd(h),
		newBackupCmd(h),
		newVerifyCmd(h),
		newStatusCmd(h),
		newDashboardCmd(h),
		newDoctorCmd(h),
		newCompletionCmd(),
	)

	root.AddCommand(&cobra.Command{
		Use:     "version",
		Short:   "print the installed meow version",
		GroupID: groupInfo,
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if h.Geteuid() == 0 {
				migUI := ui.New(ui.Options{Out: cmd.ErrOrStderr(), Err: cmd.ErrOrStderr(), Runner: h.Runner})
				if _, err := update.MigrateServer(cmdCtx(cmd), update.MigrateOptions{Root: h.Root, Runner: h.Runner, UI: migUI}); err != nil {
					return err
				}
			}
			fmt.Fprintf(cmd.OutOrStdout(), "meow %s\n", buildinfo.Version)
			return nil
		},
	})
	return root
}

// commandOp names this invocation in lock holder records: the command path,
// plus the first argument when it is a domain. Other arguments and flags can
// hold secrets, so they never appear.
func commandOp(cmd *cobra.Command, args []string) string {
	op := cmd.CommandPath()
	if len(args) > 0 && site.ValidDomain(args[0]) {
		op += " " + args[0]
	}
	return op
}

func newCompletionCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "completion [bash|zsh|fish|powershell]",
		Short: "print a shell completion script",
		Long: `Print a completion script for bash, zsh, fish or PowerShell to stdout.
Load it from your shell's startup file to complete meow commands and flags.`,
		Example: `  meow completion bash > /etc/bash_completion.d/meow
  meow completion zsh > "${fpath[1]}/_meow"
  meow completion fish > ~/.config/fish/completions/meow.fish`,
		GroupID:   groupInfo,
		ValidArgs: []string{"bash", "zsh", "fish", "powershell"},
		Args:      cobra.MatchAll(cobra.ExactArgs(1), cobra.OnlyValidArgs),
		RunE: func(cmd *cobra.Command, args []string) error {
			root := cmd.Root()
			out := cmd.OutOrStdout()
			switch args[0] {
			case "bash":
				return root.GenBashCompletionV2(out, true)
			case "zsh":
				return root.GenZshCompletion(out)
			case "fish":
				return root.GenFishCompletion(out, true)
			case "powershell":
				return root.GenPowerShellCompletionWithDesc(out)
			}
			return nil
		},
	}
}

// Run executes the CLI with args (excluding the program name) and returns the exit code.
// Errors print "meow: <error>" to stderr; an unknown command also prints the usage there.
func Run(args []string, stdout, stderr io.Writer) int {
	return RunWith(args, stdout, stderr, currentDefaultHost())
}

// RunWith executes the CLI with the provided Host collaborators. On a
// terminal that allows colour, the "meow:" error prefix is bold red.
func RunWith(args []string, stdout, stderr io.Writer, host Host) int {
	root := NewRootWith(stdout, stderr, host)
	root.SetArgs(args)
	if args == nil {
		root.SetArgs([]string{})
	}
	cmd, err := root.ExecuteC()
	if err == nil {
		return 0
	}
	h := host.withDefaults()
	prefix := "meow:"
	if h.StderrIsTerminal(stderr) && h.Getenv("NO_COLOR") == "" && h.Getenv("TERM") != "dumb" {
		prefix = "\x1b[1;31mmeow:\x1b[0m"
	}
	fmt.Fprintf(stderr, "%s %v\n", prefix, err)
	if cmd == root && len(args) > 0 { // unknown command or bad root flag: show how to use it
		fmt.Fprint(stderr, root.UsageString())
	}
	if coded, ok := errors.AsType[*exitCodeError](err); ok {
		return coded.code
	}
	return 1
}

// stderrIsTerminal reports whether w is a terminal file.
func stderrIsTerminal(w io.Writer) bool {
	f, ok := w.(*os.File)
	return ok && term.IsTerminal(f.Fd())
}
