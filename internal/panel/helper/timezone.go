package helper

import (
	"context"
	"encoding/json"
	"strings"

	"meow/internal/core/hostlock"
	"meow/internal/panel/helper/rpc"
)

// timezoneInfo reads the zone systemd reports and the zone names it accepts.
func (s *Server) timezoneInfo(ctx context.Context) (rpc.TimezoneInfo, error) {
	cur, err := s.run(ctx, rpc.CodeExecFailed, "timedatectl", "show", "--property=Timezone", "--value")
	if err != nil {
		return rpc.TimezoneInfo{}, err
	}
	list, err := s.run(ctx, rpc.CodeExecFailed, "timedatectl", "list-timezones", "--no-pager")
	if err != nil {
		return rpc.TimezoneInfo{}, err
	}
	info := rpc.TimezoneInfo{Zone: strings.TrimSpace(string(cur)), Zones: []string{}}
	info.Zones = append(info.Zones, strings.Fields(string(list))...)
	return info, nil
}

func (s *Server) timezoneGet(ctx context.Context, raw json.RawMessage) (any, error) {
	if _, err := decodeArgs[struct{}](raw); err != nil {
		return nil, err
	}
	return s.timezoneInfo(ctx)
}

// timezoneSet changes the host timezone, then schedules an nginx restart so
// its logs follow. The zone must be one timedatectl lists; nothing else reaches
// the command line.
//
// nginx is never restarted inline: the panel is served through nginx, and a
// restart drops the connection that carries this very reply, so the browser
// would see a network error although the zone changed. A reload keeps the
// connection but does not make nginx pick up a new zone.
func (s *Server) timezoneSet(ctx context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeArgs[rpc.TimezoneArgs](raw)
	if err != nil {
		return nil, err
	}
	info, err := s.timezoneInfo(ctx)
	if err != nil {
		return nil, err
	}
	known := false
	for _, z := range info.Zones {
		if z == a.Zone {
			known = true
			break
		}
	}
	if !known {
		return nil, errf(rpc.CodeInvalidArgs, "unknown timezone")
	}
	if _, err := s.run(ctx, rpc.CodeExecFailed, "timedatectl", "set-timezone", "--", a.Zone); err != nil {
		return nil, err
	}
	info.Zone = a.Zone
	// Best effort: the zone is set; a running nginx only keeps the old one
	// in its logs until its next restart.
	info.NginxRestarting = s.scheduleNginxRestart(ctx) == nil
	return info, nil
}

// nginxRestartUnit prefixes the transient units scheduleNginxRestart starts.
const nginxRestartUnit = "meow-nginx-tz-restart-"

// nginxRestartDelay is how long after the reply nginx restarts.
const nginxRestartDelay = "3s"

// nginxRestartScript restarts nginx under the nginx/PHP configuration lock
// ($1), like the certbot renewal hook: a restart must never load a config a
// meow process is still writing. Unlike that hook it does not fall back to an
// unlocked restart when the lock stays busy, since restarting into a
// half-written config stops nginx (a reload would keep the old one); the
// new zone then waits for the next restart. Without flock or the lock
// directory it restarts unlocked.
const nginxRestartScript = `lock="$1"
if command -v flock >/dev/null 2>&1 && [ -d "${lock%/*}" ]; then
	umask 077
	exec flock -w 120 "$lock" systemctl try-restart nginx
fi
exec systemctl try-restart nginx`

// scheduleNginxRestart starts a transient timer that runs
// nginxRestartScript in its own unit nginxRestartDelay from now, after the
// reply has gone out. Like packages.upgrade, the work runs outside the
// helper's sandbox and the helper takes no lock for it (ADR 0001 rule A):
// the unit takes the config lock itself when it fires. A timer still pending
// from an earlier save is stopped first, so quick repeated saves leave one
// restart. A restart that already fired is not stopped; it ran for the
// earlier zone. Actions run one at a time under s.mu, so no two calls race
// between the stop and the start.
func (s *Server) scheduleNginxRestart(ctx context.Context) error {
	_, _ = s.run(ctx, rpc.CodeExecFailed, "systemctl", "stop", nginxRestartUnit+"*.timer")
	id, err := newJobID()
	if err != nil {
		return err
	}
	_, err = s.run(ctx, rpc.CodeExecFailed, "systemd-run",
		"--quiet", "--collect", "--unit="+nginxRestartUnit+id,
		"--on-active="+nginxRestartDelay, "--timer-property=RemainAfterElapsed=no",
		"--", "/bin/sh", "-c", nginxRestartScript, "sh", hostlock.Path(s.cfg.Root, "config"))
	return err
}
