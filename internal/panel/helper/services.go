package helper

import (
	"cmp"
	"context"
	"encoding/json"
	"slices"
	"strings"

	"meow/internal/core/state"
	"meow/internal/panel/helper/rpc"
)

var svcOps = map[string]bool{"start": true, "stop": true, "restart": true, "reload": true}

// servicePHP authorizes a systemd unit and returns its PHP metadata when it
// belongs to the live inventory. Startup units unrelated to PHP remain usable
// even if the PHP inventory cannot be read.
func (s *Server) servicePHP(unit string) (*state.PHP, error) {
	if s.staticUnits[unit] {
		return nil, nil
	}
	inventory, err := s.loadPHPInventory()
	if err != nil {
		return nil, err
	}
	if !inventory.fallback || s.units[unit] {
		for _, p := range inventory.versions {
			if p.FPMService != "" && p.FPMService == unit {
				return &p, nil
			}
		}
	}
	return nil, &rpc.Error{Code: rpc.CodeInvalidArgs, Field: "unit", Message: "unit not allowed"}
}

func (s *Server) svcControl(ctx context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeArgs[rpc.SvcControlArgs](raw)
	if err != nil {
		return nil, err
	}
	p, err := s.servicePHP(a.Unit)
	if err != nil {
		return nil, err
	}
	row, managed := s.managedService(a.Unit, p)
	if a.WithStatus && !managed {
		return nil, &rpc.Error{Code: rpc.CodeInvalidArgs, Field: "unit", Message: "unit not allowed"}
	}
	if !svcOps[a.Op] && (a.Op != "status" || a.WithStatus) {
		return nil, &rpc.Error{Code: rpc.CodeInvalidArgs, Field: "op", Message: "invalid service action"}
	}
	if (a.Op == "reload" || a.Op == "restart") && configUnit(a.Unit, p) {
		// Never load a change another process is still writing.
		lockCtx, unlock, he := s.lock(ctx, configLock, "")
		if he != nil {
			return nil, he
		}
		defer unlock()
		ctx = lockCtx
	}
	if a.Op == "status" {
		active, err := s.serviceActiveState(ctx, a.Unit)
		if err != nil {
			return nil, err
		}
		return rpc.SvcControlResult{State: active}, nil
	}
	if _, err := s.run(ctx, rpc.CodeExecFailed, "systemctl", a.Op, "--", a.Unit); err != nil {
		return nil, err
	}
	if a.WithStatus {
		row.Status = s.serviceStatus(ctx, a.Unit)
		return rpc.SvcControlResult{Service: &row}, nil
	}
	return rpc.SvcControlResult{}, nil
}

func (s *Server) serviceActiveState(ctx context.Context, unit string) (string, error) {
	out, err := s.run(ctx, rpc.CodeExecFailed, "systemctl", "show", "--property=ActiveState", "--value", "--", unit)
	return strings.TrimSpace(string(out)), err
}

func normalizeServiceStatus(active string) string {
	if active == "" {
		return "unknown"
	}
	return rpc.NormalizeServiceState(active)
}

func (s *Server) serviceStatus(ctx context.Context, unit string) string {
	active, err := s.serviceActiveState(ctx, unit)
	if err != nil {
		return "unknown"
	}
	return normalizeServiceStatus(active)
}

func (s *Server) managedService(unit string, p *state.PHP) (rpc.Service, bool) {
	info := rpc.UnitInfo{Unit: unit}
	switch {
	case unit == "nginx":
		info.Name, info.Kind = "nginx", "nginx"
	case unit == s.cfg.DB.Service && unit != "":
		info.Name, info.Kind = s.cfg.DB.Engine, "database"
		if info.Name == "" {
			info.Name = unit
		}
		p = nil
	case p != nil:
		info.Name, info.Kind = "PHP "+p.Ver+" FPM", "php-fpm"
	default:
		return rpc.Service{}, false
	}
	return rpc.Service{UnitInfo: info, TestConfig: configTestBin(unit, p) != ""}, true
}

func (s *Server) svcList(ctx context.Context, raw json.RawMessage) (any, error) {
	if _, err := decodeArgs[struct{}](raw); err != nil {
		return nil, err
	}
	rows := []rpc.Service{}
	seen := map[string]bool{}
	add := func(unit string, p *state.PHP) {
		if unit == "" || seen[unit] {
			return
		}
		row, managed := s.managedService(unit, p)
		if managed {
			row.Status = s.serviceStatus(ctx, unit)
			rows = append(rows, row)
			seen[unit] = true
		}
	}
	if s.staticUnits["nginx"] {
		add("nginx", nil)
	}
	if inventory, err := s.loadPHPInventory(); err == nil {
		versions := slices.Clone(inventory.versions)
		slices.SortStableFunc(versions, func(a, b state.PHP) int { return cmp.Compare(b.Ver, a.Ver) })
		for _, p := range versions {
			if !inventory.fallback || s.units[p.FPMService] {
				add(p.FPMService, &p)
			}
		}
	}
	if s.staticUnits[s.cfg.DB.Service] {
		add(s.cfg.DB.Service, nil)
	}
	for _, unit := range s.observeServices(ctx) {
		if !seen[unit.Unit] && !seen[strings.TrimSuffix(unit.Unit, ".service")] {
			rows = append(rows, rpc.Service{UnitInfo: unit.UnitInfo, Status: unit.Status, ReadOnly: true})
		}
	}
	return rows, nil
}

func (s *Server) svcObserve(ctx context.Context, raw json.RawMessage) (any, error) {
	if _, err := decodeArgs[struct{}](raw); err != nil {
		return nil, err
	}
	return s.observeServices(ctx), nil
}

func (s *Server) observeServices(ctx context.Context) []rpc.ObservedService {
	groups := []struct {
		name, kind string
		units      []string
	}{
		{"OpenSSH", "ssh", []string{"sshd.service", "ssh.service"}},
		{"OpenSSH socket", "ssh", []string{"sshd.socket", "ssh.socket"}},
		{"Fail2ban", "fail2ban", []string{"fail2ban.service"}},
		{"Meow firewall", "firewall", []string{"meow-nftables.service"}},
		{"ClamAV signature updates", "clamav", []string{"clamav-freshclam.service", "freshclam.service"}},
		{"ClamAV scan schedule", "clamav", []string{"meow-clamav-daily.timer"}},
		{"Certificate renewal", "certbot", []string{"certbot.timer", "certbot-renew.timer"}},
		{"Meow panel", "panel", []string{"meow-panel.service"}},
		{"Meow helper", "panel", []string{"meow-helper.service"}},
		{"Meow state database socket", "panel", []string{"meow-db.socket"}},
	}
	seen := map[string]bool{}
	out := []rpc.ObservedService{}
	hasClamUnit := false
	for _, group := range groups {
		for _, candidate := range group.units {
			data, err := s.run(ctx, rpc.CodeExecFailed, "systemctl", "show", "--property=Id,LoadState,ActiveState", "--", candidate)
			if err != nil {
				continue
			}
			var id, load, active string
			for line := range strings.SplitSeq(string(data), "\n") {
				key, value, _ := strings.Cut(line, "=")
				switch key {
				case "Id":
					id = value
				case "LoadState":
					load = value
				case "ActiveState":
					active = value
				}
			}
			if id == "" || load == "" || load == "not-found" || seen[id] {
				continue
			}
			seen[id] = true
			out = append(out, rpc.ObservedService{UnitInfo: rpc.UnitInfo{Unit: id, Name: group.name, Kind: group.kind}, Status: normalizeServiceStatus(active)})
			hasClamUnit = hasClamUnit || group.kind == "clamav"
		}
	}
	if !hasClamUnit {
		if data, err := s.run(ctx, rpc.CodeExecFailed, "clamscan", "--version"); err == nil && strings.HasPrefix(string(data), "ClamAV ") {
			out = append(out, rpc.ObservedService{UnitInfo: rpc.UnitInfo{Unit: "clamav", Name: "ClamAV scanner", Kind: "clamav"}, Status: "on_demand"})
		}
	}
	return out
}

// configUnit reports whether unit reads the nginx/PHP configuration that
// transactions change: nginx or a PHP-FPM service (p is its inventory entry).
func configUnit(unit string, p *state.PHP) bool {
	return unit == "nginx" || p != nil || (strings.Contains(unit, "php") && strings.Contains(unit, "fpm"))
}

func configTestBin(unit string, p *state.PHP) string {
	if unit == "nginx" {
		return "nginx"
	}
	if p != nil {
		return p.FPMBin
	}
	return ""
}

func (s *Server) svcTest(ctx context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeArgs[rpc.SvcTestArgs](raw)
	if err != nil {
		return nil, err
	}
	p, err := s.servicePHP(a.Unit)
	if err != nil {
		return nil, err
	}
	bin := configTestBin(a.Unit, p)
	if bin == "" {
		return nil, &rpc.Error{Code: rpc.CodeInvalidArgs, Field: "config", Message: "config test is only supported for nginx and php-fpm"}
	}
	lockCtx, unlock, he := s.lock(ctx, configLock, "")
	if he != nil {
		return nil, he
	}
	defer unlock()
	ctx = lockCtx
	res, err := s.cfg.Runner.Run(ctx, s.cmd(bin, "-t"))
	if err != nil && ctx.Err() != nil {
		return nil, errf(rpc.CodeTimeout, bin+": "+ctx.Err().Error())
	}
	return rpc.SvcTestResult{
		OK:     err == nil,
		Output: strings.TrimSpace(string(combinedOutput(res))),
	}, nil
}
