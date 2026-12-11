package cli

import (
	"errors"
	"fmt"

	"github.com/spf13/cobra"

	"meow/internal/core/hostdb"
)

func newBackupCmd(h Host) *cobra.Command {
	cmd := &cobra.Command{Use: "backup", Short: "back up meow's own records", GroupID: groupInfo}
	state := &cobra.Command{
		Use:   "state",
		Short: "save a verified snapshot of meow's state database",
		Long: `Copy meow's SQLite state database into a new backup folder, check that the
copy is valid, and print the folder path. Run it with sudo. It does not back
up site files or site databases.`,
		Args: cobra.NoArgs,
	}
	scheduled := state.Flags().Bool("scheduled", false, "apply scheduled snapshot retention")
	_ = state.Flags().MarkHidden("scheduled")
	state.RunE = func(cmd *cobra.Command, _ []string) error {
		h := h.withDefaults()
		if h.Geteuid() != 0 {
			return errors.New("run as root")
		}
		kind := hostdb.Manual
		if *scheduled {
			kind = hostdb.Scheduled
		}
		path, err := hostdb.Snapshot(cmdCtx(cmd), h.Root, kind)
		if err != nil {
			return fmt.Errorf("backup host state: %w", err)
		}
		fmt.Fprintln(cmd.OutOrStdout(), path)
		return nil
	}
	cmd.AddCommand(state)
	return cmd
}
