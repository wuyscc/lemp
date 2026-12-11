package cli

import (
	"errors"

	"github.com/spf13/cobra"

	"meow/internal/core/paneladmin"
)

func newPanelResetPasswordCmd(h Host) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "reset-password",
		Short: "reset a panel login password and end its web sessions",
		Long: `Set a new password for an existing panel account and sign it out of every
browser. It asks for the password twice, so run it with sudo in an
interactive terminal.`,
		Example: `  meow panel reset-password --user admin`,
		Args:    cobra.NoArgs,
	}
	username := cmd.Flags().String("user", "", "existing panel username")
	_ = cmd.MarkFlagRequired("user")
	cmd.RunE = cliRun(h, func(e *cliEnv, _ []string) error {
		if *username == "" {
			return errors.New("--user must name an existing panel account")
		}
		if _, err := e.loadInstalled(); err != nil {
			return err
		}
		manager := e.stack.Panel()
		if e.dry {
			return manager.ResetPassword(e.ctx, *username, "")
		}
		if !e.hasInstallTerminal() {
			return errors.New("password reset requires an interactive terminal")
		}
		prompt := *e.prompter
		prompt.Getenv = func(string) string { return "" }
		password, err := prompt.AskSecret("PANEL_RESET_PASSWORD", "New panel password")
		if err != nil {
			return err
		}
		if err := paneladmin.ValidatePassword(password); err != nil {
			return err
		}
		confirm, err := prompt.AskSecret("PANEL_RESET_CONFIRM", "Confirm panel password")
		if err != nil {
			return err
		}
		if password != confirm {
			return errors.New("passwords do not match")
		}
		if err := manager.ResetPassword(e.ctx, *username, password); err != nil {
			return err
		}
		e.ui.OK("Panel password reset and existing web sessions revoked")
		return nil
	})
	return cmd
}
