package cli

import (
	"encoding/json"
	"fmt"

	"github.com/spf13/cobra"

	"meow/internal/core/isolation"
	"meow/internal/core/sys"
)

func newIsolationCmd(h Host) *cobra.Command {
	root := &cobra.Command{
		Use:     "isolation",
		Short:   "status   show whether the server is ready for isolated sites",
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
		Short: "show whether the server is ready for isolated sites",
		Args:  cobra.NoArgs,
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
		Use:    "account",
		Short:  "create or remove a site account (used by the panel helper)",
		Hidden: true,
	}
	var wantUser, creationKey string
	add := &cobra.Command{
		Use:   "add <domain>",
		Short: "provision a site account and print its registry entry as JSON",
		Args:  cobra.ExactArgs(1),
		RunE: cliRun(h, func(e *cliEnv, args []string) error {
			entry, _, err := accountProvisioner(e).ProvisionForCreation(e.ctx, args[0], wantUser, creationKey)
			if err != nil {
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
		Args:  cobra.ExactArgs(1),
		RunE: cliRun(h, func(e *cliEnv, args []string) error {
			return accountProvisioner(e).Retire(e.ctx, args[0], hostID, deleteFiles)
		}),
	}

	remove.Flags().StringVar(&hostID, "host-id", "", "expected site identity")
	remove.Flags().BoolVar(&deleteFiles, "delete-files", false, "delete files for the expected site identity")
	pmaCmd := &cobra.Command{
		Use:    "pma",
		Short:  "create or remove the meow-pma system user",
		Hidden: true,
	}
	pmaCmd.AddCommand(
		&cobra.Command{
			Use:   "add",
			Short: "create the meow-pma system user",
			Args:  cobra.NoArgs,
			RunE: cliRun(h, func(e *cliEnv, _ []string) error {
				return sys.EnsureSystemUser(e.ctx, e.runner, "meow-pma", "")
			}),
		},
		&cobra.Command{
			Use:   "remove",
			Short: "remove the meow-pma system user",
			Args:  cobra.NoArgs,
			RunE: cliRun(h, func(e *cliEnv, _ []string) error {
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
