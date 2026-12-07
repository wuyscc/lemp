package stack

import (
	"fmt"
	"strings"

	"meow/internal/core/state"
)

// ServiceUnits returns all installed stack systemd unit names in display order:
// nginx, optional database unit, and all PHP-FPM units.
func ServiceUnits(env *state.Env, d StatusDistro) []string {
	units := []string{"nginx"}
	if db := DBServiceUnit(env); db != "" {
		units = append(units, db)
	}
	units = append(units, PHPServiceUnits(env, d)...)
	return units
}

// ResolveServiceUnits resolves a service target ("nginx", "db", "php", or an
// explicit systemd unit name) into concrete unit names for the given env.
func ResolveServiceUnits(env *state.Env, d StatusDistro, target string) ([]string, error) {
	t := strings.TrimSpace(target)
	if t == "" || strings.ContainsAny(t, " \t\n\r") {
		return nil, fmt.Errorf("invalid service unit %q", target)
	}
	switch t {
	case "nginx":
		return []string{"nginx"}, nil
	case "db":
		if u := DBServiceUnit(env); u != "" {
			return []string{u}, nil
		}
		return nil, fmt.Errorf("no database service is installed")
	case "php":
		units := PHPServiceUnits(env, d)
		if len(units) == 0 {
			return nil, fmt.Errorf("no PHP-FPM service is installed")
		}
		return units, nil
	default:
		return []string{t}, nil
	}
}
