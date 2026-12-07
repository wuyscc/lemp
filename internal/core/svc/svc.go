// Package svc wraps systemctl (port of the service helpers in init/lib/pkg.sh).
package svc

import (
	"context"

	"meow/internal/core/sys"
	"meow/internal/core/ui"
)

// Manager runs systemctl actions.
type Manager struct {
	UI     *ui.UI
	Runner sys.Runner
}

func (m Manager) run(ctx context.Context, desc string, args ...string) error {
	return m.UI.Run(ctx, desc, sys.Cmd{Name: "systemctl", Args: args})
}

// Enable enables and starts unit.
func (m Manager) Enable(ctx context.Context, unit string) error {
	return m.run(ctx, "Enabling and starting "+unit, "enable", "--now", unit)
}

// Start starts unit.
func (m Manager) Start(ctx context.Context, unit string) error {
	return m.run(ctx, "Starting "+unit, "start", unit)
}

// Stop stops unit.
func (m Manager) Stop(ctx context.Context, unit string) error {
	return m.run(ctx, "Stopping "+unit, "stop", unit)
}

// Restart restarts unit.
func (m Manager) Restart(ctx context.Context, unit string) error {
	return m.run(ctx, "Restarting "+unit, "restart", unit)
}

// Reload reloads unit.
func (m Manager) Reload(ctx context.Context, unit string) error {
	return m.run(ctx, "Reloading "+unit, "reload", unit)
}

// Active reports whether unit is active.
func (m Manager) Active(ctx context.Context, unit string) bool {
	return m.query(ctx, "is-active", unit)
}

// Enabled reports whether unit is enabled.
func (m Manager) Enabled(ctx context.Context, unit string) bool {
	return m.query(ctx, "is-enabled", unit)
}

func (m Manager) query(ctx context.Context, verb, unit string) bool {
	_, err := m.Runner.Run(ctx, sys.Cmd{Name: "systemctl", Args: []string{verb, "--quiet", unit}})
	return err == nil
}
