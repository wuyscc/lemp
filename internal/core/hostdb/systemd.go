package hostdb

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"meow/internal/core/sys"
)

const (
	ServiceUser     = "meow-db"
	DatabaseService = "meow-db.service"
	DatabaseSocket  = "meow-db.socket"
	PanelDependency = "meow-panel.service.d/state-db.conf"
	BackupService   = "meow-state-backup.service"
	BackupTimer     = "meow-state-backup.timer"
)

func InstallSchedule(ctx context.Context, root string, runner sys.Runner) error {
	dir := sys.NewRoot(root).Path("etc/systemd/system")
	const service = `[Unit]
Description=Back up meow host state

[Service]
Type=oneshot
ExecStart=/usr/local/bin/meow backup state --scheduled
UMask=0077
`
	const timer = `[Unit]
Description=Back up meow host state daily

[Timer]
OnCalendar=daily
Persistent=true

[Install]
WantedBy=timers.target
`
	for name, body := range map[string]string{BackupService: service, BackupTimer: timer} {
		if err := writeUnit(dir, name, body); err != nil {
			return err
		}
	}
	if _, err := runner.Run(ctx, sys.Cmd{Name: "systemctl", Args: []string{"enable", "--now", BackupTimer}}); err != nil {
		return fmt.Errorf("enable daily state backup: %w", err)
	}
	return nil
}

// ConfigurePanel prepares the shared schema, dedicated account and socket
// units. The caller reloads systemd before starting or restarting the panel.
func ConfigurePanel(ctx context.Context, root, unitDir, bin string, runner sys.Runner) error {
	r := sys.NewRoot(root)
	if err := Initialize(ctx, root); err != nil {
		return err
	}
	path := r.Path(Path)
	db, err := Open(path, false)
	if err != nil {
		return err
	}
	if err := errors.Join(MigratePanel(ctx, db), db.Close()); err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := sys.EnsureSystemUser(ctx, runner, ServiceUser, dir); err != nil {
		return err
	}
	if err := os.Chmod(dir, 0700); err != nil {
		return err
	}
	for _, file := range []string{path, path + "-wal", path + "-shm"} {
		info, err := os.Lstat(file)
		if errors.Is(err, os.ErrNotExist) && file != path {
			continue
		}
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("invalid database file %s", file)
		}
		if err := os.Chmod(file, 0600); err != nil && !(file != path && errors.Is(err, os.ErrNotExist)) {
			return err
		}
		if file == path || info.Mode().Perm() != 0600 {
			if err := sys.Chown(ctx, runner, file, ServiceUser, ServiceUser); err != nil {
				return err
			}
		}
	}
	if err := sys.Chown(ctx, runner, dir, ServiceUser, ServiceUser); err != nil {
		return err
	}
	const service = `[Unit]
Description=meow restricted panel database
Requires=meow-db.socket
After=meow-db.socket

[Service]
User=meow-db
Group=meow-db
ExecStart=@BIN@ state-db
UMask=0077
Restart=on-failure
NoNewPrivileges=yes
PrivateTmp=yes
PrivateDevices=yes
ProtectSystem=strict
ProtectHome=yes
ProtectKernelTunables=yes
ProtectKernelModules=yes
ProtectControlGroups=yes
RestrictAddressFamilies=AF_UNIX
RestrictSUIDSGID=yes
ReadWritePaths=/var/lib/lemp/meow-db
`
	const socket = `[Unit]
Description=meow panel database socket

[Socket]
ListenStream=/run/meow-db.sock
SocketUser=meow-db
SocketGroup=lemp
SocketMode=0660
RemoveOnStop=yes
`
	const dependency = `[Unit]
Requires=meow-db.socket
After=meow-db.socket
`
	for name, body := range map[string]string{
		DatabaseService: strings.ReplaceAll(service, "@BIN@", bin),
		DatabaseSocket:  socket,
		PanelDependency: dependency,
	} {
		if err := writeUnit(unitDir, name, body); err != nil {
			return err
		}
	}
	return nil
}

func writeUnit(dir, name, body string) error {
	path := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return err
	}
	return sys.WriteFile(path, []byte(body), 0644)
}
