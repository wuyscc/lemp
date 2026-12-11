package panel

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"meow/internal/core/hostdb"
	"meow/internal/core/paneladmin"
	"meow/internal/core/sys"
)

type adminSetup struct {
	paneladmin.SetupResult
	credentialFile string
}

func (m *Manager) adminCredentialFile() string {
	return sys.NewRoot(m.State.Root).Path("root/.meow-lemp/panel-admin.txt")
}

func (m *Manager) initializeAdmin(ctx context.Context, username, password string) (adminSetup, error) {
	var setup adminSetup
	res, err := m.Runner.Run(ctx, sys.Cmd{
		Name:  m.binPath(),
		Args:  []string{"setup-admin", "-data", m.dataDir(), "-user", username, "-state-db", sys.NewRoot(m.State.Root).Path(hostdb.Path)},
		Stdin: strings.NewReader(password),
	})
	if err != nil {
		return setup, fmt.Errorf("configuring panel administrator (install a meow-panel binary from the same release as meow): %w", err)
	}
	if err := json.Unmarshal(res.Stdout, &setup.SetupResult); err != nil {
		return adminSetup{}, errors.New("could not read the panel administrator setup result")
	}
	if !setup.Created || setup.Password == "" {
		return setup, nil
	}

	// Keep a recovery copy until the successful install can show the password
	// on the controlling terminal. Unattended installs retain that copy.
	path := m.adminCredentialFile()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return adminSetup{}, fmt.Errorf("creating panel credential directory: %w", err)
	}
	data := fmt.Appendf(nil, "Panel admin username: %s\nPanel admin password: %s\n", setup.Username, setup.Password)
	if err := sys.WriteFile(path, data, 0o600); err != nil {
		return adminSetup{}, fmt.Errorf("saving generated panel credentials; reset the password with sudo meow panel reset-password --user %s: %w", setup.Username, err)
	}
	setup.credentialFile = path
	return setup, nil
}

func (m *Manager) showAdminSetup(setup adminSetup) error {
	u := m.ui()
	if !setup.Created {
		u.Info("Kept the existing panel account")
		if _, err := os.Stat(m.adminCredentialFile()); err == nil {
			u.Info("Initial panel credentials are stored in %s", m.adminCredentialFile())
		}
		return nil
	}
	u.Info("Panel admin user: %s", setup.Username)
	if setup.Password == "" {
		return nil
	}
	firstSignIn := "At your first sign-in, the panel will ask you to set a new password."
	terminal, err := os.OpenFile("/dev/tty", os.O_WRONLY, 0)
	if err != nil {
		u.Info("Initial panel credentials are stored in %s", setup.credentialFile)
		u.Info("%s", firstSignIn)
		return nil
	}
	_, showErr := fmt.Fprintf(terminal, "  Generated panel admin password: %s\n", setup.Password)
	closeErr := terminal.Close()
	if err := errors.Join(showErr, closeErr); err != nil {
		u.Info("Initial panel credentials are stored in %s", setup.credentialFile)
		u.Info("%s", firstSignIn)
		return nil
	}
	u.Info("This password is shown only once. %s", firstSignIn)
	if err := os.Remove(setup.credentialFile); err != nil {
		return fmt.Errorf("removing the temporary panel credentials at %s: %w", setup.credentialFile, err)
	}
	return nil
}

// ResetPassword invokes the local panel account manager with root database access.
func (m *Manager) ResetPassword(ctx context.Context, username, password string) error {
	if m.ui().DrySkip("reset the panel password and revoke existing sessions") {
		return nil
	}
	if err := paneladmin.ValidatePassword(password); err != nil {
		return err
	}
	_, err := m.Runner.Run(ctx, sys.Cmd{
		Name:  m.binPath(),
		Args:  []string{"reset-password", "-data", m.dataDir(), "-user", username, "-state-db", sys.NewRoot(m.State.Root).Path(hostdb.Path)},
		Stdin: strings.NewReader(password),
	})
	if err != nil {
		return fmt.Errorf("resetting panel password for %q (check the username and installed panel version): %w", username, err)
	}
	path := m.adminCredentialFile()
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err == nil {
		first, _, _ := strings.Cut(string(data), "\n")
		if first == "Panel admin username: "+username {
			err = os.Remove(path)
		}
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		m.ui().Warn("Could not clear initial panel credentials at %s: %v", path, err)
	}
	return nil
}
