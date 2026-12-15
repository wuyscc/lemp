package cli

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/spf13/cobra"

	"meow/internal/core/isolation"
	"meow/internal/core/sys"
)

func newIsolationCmd(h Host) *cobra.Command {
	root := &cobra.Command{
		Use:     "isolation",
		Short:   "check per-site user isolation",
		GroupID: groupSetup,
		Args: func(cmd *cobra.Command, args []string) error {
			if len(args) > 0 {
				return fmt.Errorf("unknown command %q for %q", args[0], cmd.CommandPath())
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, _ []string) error {
			return cmd.Help()
		},
	}
	root.PersistentFlags().Bool("dry-run", false, "preview changes without modifying the system")

	status := &cobra.Command{
		Use:   "status",
		Short: "show whether isolation is enabled and how many sites use it",
		Long: `Show whether this server is ready to run sites under their own system user,
and how many sites already do. It changes nothing; run it with sudo.`,
		Args: cobra.NoArgs,
		RunE: cliRun(h, func(e *cliEnv, _ []string) error {
			if _, err := e.loadInstalled(); err != nil {
				return err
			}
			sites, err := isolation.RegistryAt(e.root).List()
			if err != nil {
				return err
			}
			state := "disabled"
			if e.stack.Isolation().Enabled() {
				state = "enabled"
			}
			fmt.Fprintf(e.out, "Isolation: %s\nIsolated sites: %d\n", state, len(sites))
			return nil
		}),
	}

	root.AddCommand(status, newIsolationAccountCmd(h))
	return root
}

func newIsolationAccountCmd(h Host) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "account",
		Short: "create or remove a site account for the panel helper",
		Long: `Create or remove the system user that runs an isolated site. The panel helper
calls these commands; you do not need to run them by hand.`,
		Hidden: true,
	}
	var wantUser, creationKey string
	add := &cobra.Command{
		Use:   "add <domain>",
		Short: "create a site account and print its registry entry as JSON",
		Long: `Create the system user for DOMAIN, record it in the isolation registry and
print the entry as JSON. Run it with sudo.`,
		Example: `  meow isolation account add example.com
  meow isolation account add example.com --user example`,
		Args: cobra.ExactArgs(1),
		RunE: cliRunQuiet(h, func(e *cliEnv, args []string) error {
			entry, _, err := accountProvisioner(e).ProvisionForCreation(e.ctx, args[0], wantUser, creationKey)
			if err != nil {
				switch {
				case errors.Is(err, isolation.ErrSiteFilesExist):
					return &exitCodeError{err, isolation.ExitSiteFilesExist}
				case errors.Is(err, isolation.ErrUserTaken):
					return &exitCodeError{err, isolation.ExitUserTaken}
				case errors.Is(err, isolation.ErrUserMismatch):
					return &exitCodeError{err, isolation.ExitUserMismatch}
				}
				return err
			}
			return json.NewEncoder(e.out).Encode(entry)
		}),
	}
	add.Flags().StringVar(&wantUser, "user", "", "system user name for the site")
	add.Flags().StringVar(&creationKey, "creation-key", "", "identifier for a retried panel account creation")

	var hostID string
	var deleteFiles bool
	remove := &cobra.Command{
		Use:   "remove <domain>",
		Short: "remove a site account",
		Long: `Remove the system user for DOMAIN and its isolation registry entry. Site files
stay unless you pass --delete-files with the site's --host-id. Run it with sudo.`,
		Example: `  meow isolation account remove example.com
  meow isolation account remove example.com --host-id ID --delete-files`,
		Args: cobra.ExactArgs(1),
		RunE: cliRunQuiet(h, func(e *cliEnv, args []string) error {
			return accountProvisioner(e).Retire(e.ctx, args[0], hostID, deleteFiles)
		}),
	}

	remove.Flags().StringVar(&hostID, "host-id", "", "expected site identity")
	remove.Flags().BoolVar(&deleteFiles, "delete-files", false, "delete files for the expected site identity")
	pmaCmd := &cobra.Command{
		Use:    "pma",
		Short:  "create or remove the meow-pma system user",
		Long:   "Create or remove the system user that runs phpMyAdmin. The panel helper calls these commands.",
		Hidden: true,
	}
	pmaCmd.AddCommand(
		&cobra.Command{
			Use:   "add",
			Short: "create the meow-pma system user",
			Long:  "Create the meow-pma system user if it does not exist. Run it with sudo.",
			Args:  cobra.NoArgs,
			RunE: cliRunQuiet(h, func(e *cliEnv, _ []string) error {
				return sys.EnsureSystemUser(e.ctx, e.runner, "meow-pma", "")
			}),
		},
		&cobra.Command{
			Use:   "remove",
			Short: "remove the meow-pma system user",
			Long:  "Remove the meow-pma system user. Run it with sudo.",
			Args:  cobra.NoArgs,
			RunE: cliRunQuiet(h, func(e *cliEnv, _ []string) error {
				return sys.RemoveSystemUser(e.ctx, e.runner, "meow-pma")
			}),
		},
	)

	cmd.AddCommand(add, remove, pmaCmd)
	return cmd
}

func accountProvisioner(e *cliEnv) isolation.Provisioner {
	if e.stack.Distro == nil {
		_, _ = e.stack.EnsureDistro()
	}
	if env, err := e.state.LoadEnv(); err == nil {
		e.stack.Env = env
	}
	return e.stack.Site().Provisioner()
}
