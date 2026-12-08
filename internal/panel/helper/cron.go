package helper

import (
	"context"
	"encoding/json"
	"strings"

	"meow/internal/core/isolation"
	"meow/internal/core/state"
	"meow/internal/panel/helper/rpc"
)

// CronDir is where per-site cron files go; never taken from input. Its files
// must be root-owned and not group/world writable, which put guarantees.
const CronDir = "/etc/cron.d"

func cronFile(domain string) string { return "lemp-" + strings.ReplaceAll(domain, ".", "_") }

func (s *Server) checkCron(a rpc.CronWriteArgs) error {
	if !rpc.ValidDomain(a.Domain) {
		return errf(rpc.CodeInvalidArgs, "invalid domain")
	}
	if s.cfg.CronDir == "" {
		return errf(rpc.CodeInvalidArgs, "cron not configured")
	}
	if len(a.Entries) > rpc.MaxCronEntries {
		return errf(rpc.CodeInvalidArgs, "too many cron entries")
	}
	for _, e := range a.Entries {
		if !rpc.ValidCronSchedule(e.Schedule) {
			return errf(rpc.CodeInvalidArgs, "invalid schedule")
		}
		switch e.Kind {
		case rpc.CronPHP:
			if !rpc.ValidCronScript(e.Script) {
				return errf(rpc.CodeInvalidArgs, "invalid script path")
			}
		case rpc.CronArtisan:
			if e.Script != "" {
				return errf(rpc.CodeInvalidArgs, "artisan takes no script")
			}
		default:
			return errf(rpc.CodeInvalidArgs, "kind must be php|artisan")
		}
	}
	return nil
}

func (s *Server) cronPHPBin(ver string) (string, error) {
	var p *state.PHP
	if ver != "" {
		var err error
		p, err = s.phpInfo(ver)
		if err != nil {
			return "", err
		}
		if p == nil {
			return "", errf(rpc.CodeInvalidArgs, "php version not installed")
		}
	} else if len(s.cfg.PHP) > 0 {
		p = &s.cfg.PHP[0]
	}
	if p == nil {
		return "php", nil
	}
	family := "debian"
	if s.cfg.SELinux || strings.Contains(p.PoolDir, "/remi/") {
		family = "rhel"
	}
	return rpc.PHPBin(family, p.Ver), nil
}

func (s *Server) renderCron(a rpc.CronWriteArgs, entry isolation.Entry, paths isolation.Paths, phpBin string) (string, error) {
	type line struct {
		Enabled           bool
		Schedule, Command string
	}
	lines := make([]line, 0, len(a.Entries))
	for _, e := range a.Entries {
		lines = append(lines, line{e.Enabled, e.Schedule, rpc.CronCommand(phpBin, paths.Code, e)})
	}
	return render("cron.tmpl", struct {
		Domain, User string
		Entries      []line
	}{a.Domain, entry.User, lines})
}

// cronWrite replaces /etc/cron.d/lemp-<domain>, or removes it when there are
// no entries. cron reads the directory itself; nothing is reloaded.
func (s *Server) cronWrite(ctx context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeArgs[rpc.CronWriteArgs](raw)
	if err != nil {
		return nil, err
	}
	if err := s.checkCron(a); err != nil {
		return nil, err
	}
	if len(a.Entries) == 0 {
		_, _, err = s.remove(s.cfg.CronDir, cronFile(a.Domain))()
		return struct{}{}, err
	}
	entry, paths, err := s.registeredSite(a.Domain)
	if err != nil {
		return nil, err
	}
	phpBin, err := s.cronPHPBin(a.PHP)
	if err != nil {
		return nil, err
	}
	conf, err := s.renderCron(a, entry, paths, phpBin)
	if err != nil {
		return nil, err
	}
	_, _, err = s.put(s.cfg.CronDir, cronFile(a.Domain), conf, 0o644, -1)()
	return struct{}{}, err
}
