package cli

import (
	"path/filepath"
	"runtime"

	"github.com/spf13/cobra"

	"meow/internal/core/status"
	"meow/internal/core/update"
)

func newVersionsCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:     "versions",
		Short:   "list installable versions with LTS/EOL status",
		GroupID: groupInfo,
		Args:    cobra.NoArgs,
	}
	refresh := cmd.Flags().Bool("refresh", false, "re-probe upstream and vendor repos")
	cmd.RunE = cliRun(func(e *cliEnv, _ []string) error {
		if _, err := e.stack.EnsureDistro(); err != nil {
			return err
		}
		return e.stack.VersionsFinder(*refresh).Show(e.ctx, e.out)
	})
	return cmd
}

func newUpdateCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:     "update",
		Short:   "fetch the latest meow-lemp",
		GroupID: groupInfo,
		Args:    cobra.NoArgs,
	}
	check := cmd.Flags().Bool("check", false, "only report whether an update is available")
	cmd.Flags().Bool("dry-run", false, "preview update without replacing the binary")
	cmd.RunE = cliRun(func(e *cliEnv, _ []string) error {
		u := &update.Updater{
			HTTP:           e.http,
			UI:             e.ui,
			Prompter:       e.prompter,
			BaseURL:        e.getenv("MEOW_BASE_URL"),
			Ref:            e.getenv("MEOW_REF"),
			Arch:           runtime.GOARCH,
			BinDir:         filepath.Join(e.root, "usr/local/bin"),
			CurrentVersion: Version,
			DryRun:         e.dry,
			Root:           e.root,
			Runner:         e.runner,
		}
		return u.Run(e.ctx, *check)
	})
	return cmd
}

func newVerifyCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "verify",
		Short:   "check installed meow-lemp binaries against release checksums",
		GroupID: groupInfo,
		Args:    cobra.NoArgs,
		RunE: cliRun(func(e *cliEnv, _ []string) error {
			return update.VerifyBinary(e.ctx, update.VerifyOptions{
				HTTP:    e.http,
				UI:      e.ui,
				BaseURL: e.getenv("MEOW_BASE_URL"),
				Ref:     e.getenv("MEOW_REF"),
				Arch:    runtime.GOARCH,
				BinDir:  filepath.Join(e.root, "usr/local/bin"),
			})
		}),
	}
}

func newStatusCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "status",
		Short:   "OS, services, sites and extras",
		GroupID: groupInfo,
		Args:    cobra.NoArgs,
		RunE:    cliRun(func(e *cliEnv, _ []string) error { return e.runStatus() }),
	}
}

func (e *cliEnv) runStatus() error {
	env, err := e.loadInstalled()
	if err != nil {
		return err
	}
	return status.Show(e.ctx, status.Deps{
		UI:     e.ui,
		Runner: e.runner,
		Info:   e.stack.Info,
		Env:    *env,
		Distro: e.stack.Distro,
		Sites:  e.stack.Site(),
		PMAInstalled: func() bool {
			return e.stack.PMA().Installed()
		},
		PanelDomain: func() (string, error) {
			return e.stack.Panel().Domain()
		},
		CertbotInstalled: func() bool {
			_, err := e.lookPath("certbot")
			return err == nil
		},
	})
}
