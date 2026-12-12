package helper

import (
	"context"
	"encoding/json"
	"strings"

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
	for _, z := range strings.Fields(string(list)) {
		info.Zones = append(info.Zones, z)
	}
	return info, nil
}

func (s *Server) timezoneGet(ctx context.Context, raw json.RawMessage) (any, error) {
	if _, err := decodeArgs[struct{}](raw); err != nil {
		return nil, err
	}
	return s.timezoneInfo(ctx)
}

// timezoneSet changes the host timezone, then asks nginx to pick it up so its
// logs follow. The zone must be one timedatectl lists; nothing else reaches
// the command line.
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
	// Never restart nginx while another process is still writing its config.
	lockCtx, unlock, he := s.lock(ctx, configLock, "")
	if he != nil {
		return nil, he
	}
	defer unlock()
	// Best effort: a running service keeps the zone it started with.
	_, _ = s.run(lockCtx, rpc.CodeExecFailed, "systemctl", "try-restart", "nginx")
	info.Zone = a.Zone
	return info, nil
}
