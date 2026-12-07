package rpc

import "meow/internal/core/state"

// Units returns the systemd units allowlisted by env.json.
func Units(e *state.Env) []string {
	u := []string{"nginx"}
	for _, p := range e.PHP {
		if p.FPMService != "" {
			u = append(u, p.FPMService)
		}
	}
	if e.DB.Service != "" {
		u = append(u, e.DB.Service)
	}
	return u
}
