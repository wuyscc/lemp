package rpc

import (
	"strings"

	"meow/internal/core/state"
)

// UnitInfo describes one managed systemd unit and its display metadata.
type UnitInfo struct {
	Unit string `json:"unit"`
	Name string `json:"name"`
	Kind string `json:"kind"` // nginx | php-fpm | database
}

// ObservedService is an installed service or timer with read-only status.
type ObservedService struct {
	UnitInfo
	Status string `json:"status"`
}

// Service is a managed or observed entry in the Services inventory.
type Service struct {
	UnitInfo
	Status     string `json:"status"`
	ReadOnly   bool   `json:"read_only,omitempty"`
	TestConfig bool   `json:"test_config,omitempty"`
}

// NormalizeServiceState maps raw systemd unit states to "active", "failed", or "inactive".
func NormalizeServiceState(raw string) string {
	switch strings.TrimSpace(raw) {
	case "active", "reloading", "activating":
		return "active"
	case "failed":
		return "failed"
	default:
		return "inactive"
	}
}

// Services returns the managed systemd units with display metadata for the
// given live PHP versions and database configuration.
func Services(phps []PHPVersionInfo, db state.DB) []UnitInfo {
	out := []UnitInfo{{Unit: "nginx", Name: "nginx", Kind: "nginx"}}
	for _, p := range phps {
		if p.FPMService != "" {
			out = append(out, UnitInfo{Unit: p.FPMService, Name: "PHP " + p.Version + " FPM", Kind: "php-fpm"})
		}
	}
	if db.Service != "" {
		name := db.Engine
		if name == "" {
			name = db.Service
		}
		out = append(out, UnitInfo{Unit: db.Service, Name: name, Kind: "database"})
	}
	return out
}

// ServicesFromEnv returns the managed systemd units derived from env.json.
func ServicesFromEnv(e *state.Env) []UnitInfo {
	if e == nil {
		return Services(nil, state.DB{})
	}
	phps := make([]PHPVersionInfo, 0, len(e.PHP))
	for _, p := range e.PHP {
		phps = append(phps, PHPVersionInfo{Version: p.Ver, FPMService: p.FPMService})
	}
	return Services(phps, e.DB)
}

// Units returns the systemd units allowlisted by env.json.
func Units(e *state.Env) []string {
	svcs := ServicesFromEnv(e)
	u := make([]string, 0, len(svcs))
	for _, s := range svcs {
		u = append(u, s.Unit)
	}
	return u
}
