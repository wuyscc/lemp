package distro

import (
	"context"

	"meow/internal/core/svc"
)

// Host adapts a Distro and a service manager to txn.Host.
type Host struct {
	D Distro
	S svc.Manager
}

// NginxFixLabels forwards to the distro.
func (h Host) NginxFixLabels(ctx context.Context) error { return h.D.NginxFixLabels(ctx) }

// PHPFPMBin forwards to the distro.
func (h Host) PHPFPMBin(ver string) string { return h.D.PHPFPMBin(ver) }

// PHPFPMService forwards to the distro.
func (h Host) PHPFPMService(ver string) string { return h.D.PHPFPMService(ver) }

// Reload reloads a service.
func (h Host) Reload(ctx context.Context, s string) error { return h.S.Reload(ctx, s) }

// Restart restarts a service.
func (h Host) Restart(ctx context.Context, s string) error { return h.S.Restart(ctx, s) }
