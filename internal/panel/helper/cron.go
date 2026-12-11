package helper

import (
	"context"
	"encoding/json"
	"strings"

	"meow/internal/core/isolation"
	"meow/internal/core/stack/siteschedule"
	"meow/internal/core/state"
	"meow/internal/panel/helper/rpc"
)

// CronDir is where per-site cron files go; never taken from input. Its files
// must be root-owned and not group/world writable, which put guarantees.
const CronDir = siteschedule.Dir

func (s *Server) checkCron(a rpc.CronWriteArgs) error {
	if !rpc.ValidDomain(a.Domain) {
		return errf(rpc.CodeInvalidArgs, "invalid domain")
	}
	if a.HostID != "" && !isolation.ValidID(a.HostID) {
		return errf(rpc.CodeInvalidArgs, "invalid site identity")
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
	// Match site teardown's lock order, including when the CLI retires a site.
	lockCtx, unlock, err := isolation.LockLifecycle(ctx, s.cfg.Root, a.Domain)
	if err != nil {
		return nil, err
	}
	defer unlock()
	ctx = lockCtx
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var user, codeDir, phpBin string
	if len(a.Entries) > 0 || a.HostID != "" {
		entry, paths, err := s.registeredSite(a.Domain)
		if err != nil {
			return nil, err
		}
		if entry.State != isolation.StateActive || a.HostID != "" && entry.ID != a.HostID {
			return nil, errf(rpc.CodeSiteIdentityChanged, "site identity has changed")
		}
		user, codeDir = entry.User, paths.Code
	}
	if len(a.Entries) > 0 {
		phpBin, err = s.cronPHPBin(a.PHP)
		if err != nil {
			return nil, err
		}
	}
	schedules := siteschedule.Store{Dir: s.cfg.CronDir}
	_, _, err = wrapRootStep(schedules.PanelChange(a.Domain, user, codeDir, phpBin, a.Entries))()
	return struct{}{}, err
}
