package packages

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"meow/internal/core/state"
	"meow/internal/core/sys"
)

const checkService = "meow-package-check.service"
const checkTimer = "meow-package-check.timer"

// EnsureSchedule covers a stack whose previous meow binary performed the update.
func EnsureSchedule(ctx context.Context, root string, runner sys.Runner) error {
	if (state.Store{Root: root}).Get("installed") == "" {
		return nil
	}
	path := sys.NewRoot(root).Path("etc/systemd/system")
	_, serviceErr := os.Stat(filepath.Join(path, checkService))
	_, timerErr := os.Stat(filepath.Join(path, checkTimer))
	if serviceErr == nil && timerErr == nil {
		return nil
	}
	return InstallSchedule(ctx, root, runner)
}

// InstallSchedule configures a persistent daily metadata check for CLI and full
// installations. It is called by setup and by a completed self-update.
func InstallSchedule(ctx context.Context, root string, runner sys.Runner) error {
	path := sys.NewRoot(root).Path("etc/systemd/system")
	if err := os.MkdirAll(path, 0755); err != nil {
		return err
	}
	const service = `[Unit]
Description=Check meow LEMP package updates

[Service]
Type=oneshot
ExecStart=/usr/local/bin/meow update --check-packages
TimeoutStartSec=5min
`
	const timer = `[Unit]
Description=Check meow LEMP packages daily

[Timer]
OnCalendar=daily
Persistent=true

[Install]
WantedBy=timers.target
`
	for name, data := range map[string]string{checkService: service, checkTimer: timer} {
		if err := sys.WriteFile(filepath.Join(path, name), []byte(data), 0644); err != nil {
			return err
		}
	}
	if _, err := runner.Run(ctx, sys.Cmd{Name: "systemctl", Args: []string{"enable", "--now", checkTimer}}); err != nil {
		return fmt.Errorf("enable package check timer: %w", err)
	}
	return nil
}
