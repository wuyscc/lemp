package server

import (
	"context"
	"crypto/rand"
	"log"
	"strconv"
	"time"

	"github.com/gofiber/fiber/v3"

	"meow/internal/panel/api"
	"meow/internal/panel/helper/rpc"
)

// createSite keeps the creation key until the panel record and optional HTTPS
// request commit. A retry can then recover its own account after a lost helper
// reply or a panel restart, even when there is no vhost yet.
func (s *sites) createSite(in siteReq) (*Site, error) {
	st, err := s.build(in, nil)
	if err != nil {
		return nil, err
	}
	return mutateResult(&s.mu, func(ctx context.Context) (*Site, error) {
		var exists bool
		if err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM sites WHERE domain = ?)`, st.Domain).Scan(&exists); err != nil {
			return nil, err
		}
		if exists {
			return nil, &api.Error{Status: fiber.StatusConflict, Code: "conflict", Message: "a site with this domain already exists",
				Fields: []api.FieldError{{Field: "domain", Message: "already exists"}}}
		}
		key, err := s.siteCreationKey(ctx, st.Domain)
		if err != nil {
			return nil, err
		}

		plan := newStepPlan(ctx, helperErr)
		// Prepare immediately so serving can be planned with the recovered
		// state. A transport failure can be retried using the same key.
		info, err := s.h.CreateSite(ctx, rpc.SiteCreateArgs{
			Domain: st.Domain, User: st.User, CreationKey: key,
		})
		if err != nil {
			return nil, helperErr(err)
		}
		st.User, st.Dir = info.User, info.Dir
		var previous *Site
		if info.Reused && st.Status != "active" {
			// A previous attempt may have applied serving before it lost the
			// panel record. The helper discovers the actual previous pool.
			previous = &Site{Domain: st.Domain, Status: "active"}
		}
		s.planTransition(plan, previous, st)
		if err := plan.run(); err != nil {
			if !info.Reused {
				undo, cancel := context.WithTimeout(context.WithoutCancel(ctx), undoTimeout)
				defer cancel()
				if undoErr := s.h.RemoveSite(undo, rpc.SiteRemoveArgs{Domain: st.Domain, CreationKey: key}); undoErr != nil {
					log.Printf("undoing site account creation for %s: %v", st.Domain, undoErr)
					return nil, unfinished(err, []string{"create site account " + st.Domain})
				}
			}
			return nil, err
		}
		id, err := s.finishSiteCreation(ctx, st, in.LetsEncrypt)
		if err != nil {
			return nil, siteRecordError(st.Domain, "creation", true, err)
		}
		return s.get(strconv.FormatInt(id, 10))
	})
}

func (s *sites) siteCreationKey(ctx context.Context, domain string) (string, error) {
	if _, err := s.db.ExecContext(ctx, `INSERT INTO site_creations (domain, creation_key) VALUES (?, ?)
		ON CONFLICT (domain) DO NOTHING`, domain, rand.Text()); err != nil {
		return "", err
	}
	var key string
	err := s.db.QueryRowContext(ctx, `SELECT creation_key FROM site_creations WHERE domain = ?`, domain).Scan(&key)
	return key, err
}

func (s *sites) finishSiteCreation(ctx context.Context, st *Site, https *httpsRequest) (int64, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	now := time.Now().Unix()
	res, err := tx.ExecContext(ctx, `INSERT INTO sites (domain, user, dir, status, php_version, root, redirects, auth_user, auth_hash, pm, max_children, ini, ssl, imported, monitor, monitor_path, snippets, http_port, https_port, app_type, app_origin, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, append(s.values(st), now, now)...)
	if err != nil {
		return 0, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	if err := queueNewSiteHTTPS(ctx, tx, id, st.Domain, https); err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM site_creations WHERE domain = ?`, st.Domain); err != nil {
		return 0, err
	}
	return id, tx.Commit()
}

func (s *sites) updateSite(id string, in siteReq) (*Site, error) {
	return mutateResult(&s.mu, func(ctx context.Context) (*Site, error) {
		prev, err := s.get(id)
		if err != nil {
			return nil, err
		}
		st, err := s.build(in, prev)
		if err != nil {
			return nil, err
		}
		if err := s.saveSiteChange(ctx, prev, st); err != nil {
			return nil, err
		}
		return s.get(id)
	})
}

// setSiteHTTPS applies the latest settings while sites.mu is held.
func (s *sites) setSiteHTTPS(ctx context.Context, current *Site, enabled bool) error {
	if current.SSL == enabled {
		return nil
	}
	next := *current
	next.SSL, next.Imported = enabled, false
	if next.Status == "active" {
		next.recordAppOrigin()
	}
	return s.saveSiteChange(ctx, current, &next)
}

// saveSiteChange reverses schedule changes if serving or the panel write
// fails. The helper commits serving changes separately, so a failed panel
// write leaves them in place for the next attempt to reconcile.
func (s *sites) saveSiteChange(ctx context.Context, prev, next *Site) error {
	plan := newStepPlan(ctx, helperErr)
	if err := s.planSiteScheduleChange(plan, prev, next); err != nil {
		return err
	}
	servingChanged := s.planTransition(plan, prev, next)
	plan.do("update site record", func() error {
		_, err := s.db.ExecContext(ctx, `UPDATE sites SET domain = ?, user = ?, dir = ?, status = ?, php_version = ?, root = ?, redirects = ?, auth_user = ?, auth_hash = ?,
			pm = ?, max_children = ?, ini = ?, ssl = ?, imported = ?, monitor = ?, monitor_path = ?, snippets = ?, http_port = ?, https_port = ?, app_type = ?, app_origin = ?, updated_at = ? WHERE id = ?`, append(s.values(next), time.Now().Unix(), prev.ID)...)
		return siteRecordError(next.Domain, "update", servingChanged, err)
	}, nil)
	return plan.run()
}

func (s *sites) planSiteScheduleChange(plan *stepPlan, prev, next *Site) error {
	if prev.PHPVersion == next.PHPVersion {
		return nil
	}
	cj := &cronJobs{sites: s, h: s.h}
	entries, err := cj.load(prev)
	if err != nil || len(entries) == 0 {
		return err
	}
	es := make([]rpc.CronEntry, 0, len(entries))
	for _, entry := range entries {
		es = append(es, rpc.CronEntry{Schedule: entry.Schedule, Kind: entry.Kind, Script: entry.Script, Enabled: entry.Enabled})
	}
	write := func(ctx context.Context, st *Site) error {
		return s.h.CronWrite(ctx, rpc.CronWriteArgs{Domain: st.Domain, PHP: st.PHPVersion, Entries: es})
	}
	plan.call("update cron php "+next.Domain,
		func(ctx context.Context) error { return write(ctx, next) },
		func(ctx context.Context) error { return write(ctx, prev) })
	return nil
}

func (s *sites) deleteSite(id string) error {
	return mutate(&s.mu, func(ctx context.Context) error {
		prev, err := s.get(id)
		if err != nil {
			return err
		}
		hadCron := cronCount(s.db, prev.ID) > 0
		plan := newStepPlan(ctx, helperErr)
		s.planTransition(plan, prev, nil)
		plan.call("remove site account "+prev.Domain,
			func(ctx context.Context) error {
				return s.h.RemoveSite(ctx, rpc.SiteRemoveArgs{Domain: prev.Domain})
			}, nil)
		if err := plan.run(); err != nil {
			return err
		}
		if _, err := s.db.ExecContext(ctx, `DELETE FROM sites WHERE id = ?`, prev.ID); err != nil {
			return siteRecordError(prev.Domain, "delete", true, err)
		}
		if hadCron {
			dropCron(ctx, s.h, prev)
		}
		return nil
	})
}

// files reports what an active site needs: a vhost and maybe a pool. Imported sites keep
// installer-owned artifacts until their first panel save.
func files(st *Site) (vhost bool, php string) {
	if st == nil || st.Status != "active" {
		return false, ""
	}
	return true, st.PHPVersion
}

// planTransition hands the desired configuration to the helper, which owns
// validation, reload ordering and rollback of the host artifacts.
func (s *sites) planTransition(plan *stepPlan, old, next *Site) bool {
	wasServing, previousPHP := files(old)
	serving, php := files(next)
	if !wasServing && !serving {
		return false
	}
	a := rpc.SiteServingArgs{PreviousPHP: previousPHP, Adopt: old != nil && old.Imported}
	if serving {
		a.Domain = next.Domain
		vhost := vhostArgs(next, php, false)
		if old != nil {
			vhost.PreviousAppOrigin = old.AppOrigin
		}
		vhost.CheckCertificate = next.SSL && (old == nil || !old.SSL)
		a.Vhost = &vhost
		if php != "" {
			pool := poolArgs(next, php)
			a.Pool = &pool
		}
	} else {
		a.Domain = old.Domain
	}
	plan.call("apply serving configuration for "+a.Domain, func(ctx context.Context) error {
		return s.h.ApplySiteServing(ctx, a)
	}, nil)
	return true
}

func siteRecordError(domain, operation string, changed bool, err error) error {
	if err == nil || !changed {
		return err
	}
	log.Printf("save panel record after site %s %s: %v", operation, domain, err)
	return api.Err(fiber.StatusInternalServerError, "site_record_pending",
		"The host change succeeded, but the panel could not save the site record. Retry the "+operation+".")
}
