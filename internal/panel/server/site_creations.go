package server

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"strconv"
	"time"

	"github.com/gofiber/fiber/v3"

	"meow/internal/panel/api"
	"meow/internal/panel/auth"
	"meow/internal/panel/helper/rpc"
)

const (
	appCreationPending = "pending"
	appCreationReady   = "ready"
	appCreationFailed  = "failed"
)

// siteCreations owns reservations, host preparation and recovery, and final
// registration. It holds the panel site mutex across each creation mutation.
type siteCreations struct {
	sites *sites
}

type siteCreation struct {
	domain, key string
	enableHTTPS bool
	httpsEmail  string

	// Application installs retain their job identity after registration.
	jobID, tool string
	startedAt   int64
}

type appSiteStatus struct {
	SiteID int64  `json:"site_id,omitempty"`
	State  string `json:"state"`
	Error  string `json:"error,omitempty"`
}

func (r siteCreations) createDirect(u *auth.User, st *Site, in siteReq) (*Site, error) {
	return mutateSites(r.sites.records, func(ctx context.Context) (*Site, error) {
		attempt := siteCreation{domain: st.Domain, key: rand.Text()}
		if in.LetsEncrypt != nil {
			attempt.enableHTTPS = true
			attempt.httpsEmail = in.LetsEncrypt.Email
		}
		attempt, err := r.reserve(ctx, attempt)
		if err != nil {
			return nil, err
		}

		if err := r.prepareDirect(ctx, st, attempt.key, in); err != nil {
			return nil, err
		}
		id, err := r.complete(ctx, attempt, st)
		if err != nil {
			return nil, siteRecordError(st.Domain, "creation", true, err)
		}
		record, err := r.sites.records.find(u, strconv.FormatInt(id, 10))
		if err == nil {
			record.Database = st.Database
		}
		return record, err
	})
}

// prepareDirect compensates for later failures only when this call prepared
// a fresh account. A lost prepare reply or a recovered account keeps the
// keyed attempt available to the next request.
func (r siteCreations) prepareDirect(ctx context.Context, st *Site, key string, in siteReq) error {
	h := r.sites.h
	var reused bool
	plan := newStepPlan(ctx, helperErr)
	plan.call("create site account "+st.Domain, func(ctx context.Context) error {
		info, err := h.CreateSite(ctx, rpc.SiteCreateArgs{Domain: st.Domain, User: st.User, CreationKey: key})
		if err != nil {
			return err
		}
		st.User, st.Dir, st.hostID = info.User, info.Dir, info.HostID
		reused = info.Reused
		return nil
	}, func(ctx context.Context) error {
		if reused {
			return nil
		}
		_, err := h.RemoveSite(ctx, rpc.SiteRemoveArgs{Domain: st.Domain, CreationKey: key})
		return err
	})
	if in.DB {
		plan.call("create site database", func(ctx context.Context) error {
			result, err := h.CreateSiteDatabase(ctx, rpc.SiteDatabaseArgs{Domain: st.Domain, CreationKey: key, DBName: in.DBName, DBUser: in.DBUser})
			if err != nil {
				return err
			}
			st.Database = &result
			return nil
		}, nil)
	}
	plan.call("apply serving configuration for "+st.Domain, func(ctx context.Context) error {
		if args, ok := servingTransition(nil, st); ok {
			return h.ApplySiteServing(ctx, args)
		}
		if reused {
			// A prior attempt may have applied serving before losing its panel
			// record. The helper discovers and removes the existing artifacts.
			return h.ApplySiteServing(ctx, rpc.SiteServingArgs{Domain: st.Domain})
		}
		return nil
	}, nil)
	return plan.run()
}

func (r siteCreations) reserve(ctx context.Context, attempt siteCreation) (siteCreation, error) {
	tx, err := r.sites.db.BeginTx(ctx, nil)
	if err != nil {
		return siteCreation{}, err
	}
	defer tx.Rollback()
	app := attempt.jobID != ""
	blocked, err := r.sites.records.taken(ctx, tx, attempt.domain)
	if err != nil {
		return siteCreation{}, err
	}
	if !blocked {
		err = tx.QueryRowContext(ctx, `SELECT EXISTS(
			SELECT 1 FROM app_site_creations WHERE domain = ? AND state = ?
			UNION ALL SELECT 1 FROM site_creations WHERE domain = ? AND ?
		)`, attempt.domain, appCreationPending, attempt.domain, app).Scan(&blocked)
		if err != nil {
			return siteCreation{}, err
		}
	}
	if blocked {
		if app {
			return siteCreation{}, api.Err(fiber.StatusConflict, "site_exists", "A site or a creation attempt for this domain already exists.")
		}
		return siteCreation{}, &api.Error{Status: fiber.StatusConflict, Code: "conflict", Message: "a site with this domain already exists",
			Fields: []api.FieldError{{Field: "domain", Message: "already exists"}}}
	}
	if app {
		attempt.startedAt = time.Now().Unix()
		if _, err := tx.ExecContext(ctx, `INSERT INTO app_site_creations (job_id, creation_key, tool, domain, enable_https, https_email, started_at)
			VALUES (?, ?, ?, ?, ?, ?, ?)`, attempt.jobID, attempt.key, attempt.tool, attempt.domain, attempt.enableHTTPS, attempt.httpsEmail, attempt.startedAt); err != nil {
			return siteCreation{}, err
		}
	} else {
		// Reuse the key so the helper can recover the same account after a lost
		// reply or a panel restart, even when there is no vhost yet.
		if _, err := tx.ExecContext(ctx, `INSERT INTO site_creations (domain, creation_key) VALUES (?, ?)
			ON CONFLICT (domain) DO NOTHING`, attempt.domain, attempt.key); err != nil {
			return siteCreation{}, err
		}
		if err := tx.QueryRowContext(ctx, `SELECT creation_key FROM site_creations WHERE domain = ?`,
			attempt.domain).Scan(&attempt.key); err != nil {
			return siteCreation{}, err
		}
	}
	return attempt, tx.Commit()
}

func (r siteCreations) cancelApp(ctx context.Context, attempt siteCreation) error {
	_, err := r.sites.db.ExecContext(ctx, `DELETE FROM app_site_creations WHERE job_id = ? AND state = ?`,
		attempt.jobID, appCreationPending)
	return err
}

func (r siteCreations) failApp(ctx context.Context, attempt siteCreation, message string) error {
	_, err := r.sites.db.ExecContext(ctx, `UPDATE app_site_creations SET state = ?, error = ?, enable_https = 0, https_email = ''
		WHERE job_id = ? AND state = ?`, appCreationFailed, message, attempt.jobID, appCreationPending)
	return err
}

func (r siteCreations) pendingApps(ctx context.Context) ([]siteCreation, error) {
	rows, err := r.sites.db.QueryContext(ctx, `SELECT job_id, creation_key, tool, domain, enable_https, https_email, started_at
		FROM app_site_creations WHERE state = ? ORDER BY started_at, job_id`, appCreationPending)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var pending []siteCreation
	for rows.Next() {
		var attempt siteCreation
		if err := rows.Scan(&attempt.jobID, &attempt.key, &attempt.tool, &attempt.domain, &attempt.enableHTTPS, &attempt.httpsEmail, &attempt.startedAt); err != nil {
			return nil, err
		}
		pending = append(pending, attempt)
	}
	return pending, rows.Err()
}

func (r siteCreations) appStatus(ctx context.Context, jobID string) (*appSiteStatus, error) {
	var status appSiteStatus
	err := r.sites.db.QueryRowContext(ctx, `SELECT COALESCE(site_id, 0), state, error
		FROM app_site_creations WHERE job_id = ?`, jobID).Scan(&status.SiteID, &status.State, &status.Error)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &status, nil
}

// complete makes the panel record and HTTPS request visible together. A
// rollback leaves the attempt available for retry with the same host identity.
func (r siteCreations) complete(ctx context.Context, attempt siteCreation, st *Site) (int64, error) {
	tx, err := r.sites.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()

	var toolJob *string
	if attempt.jobID != "" {
		var pending bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM app_site_creations WHERE job_id = ? AND state = ?)`,
			attempt.jobID, appCreationPending).Scan(&pending); err != nil || !pending {
			return 0, err
		}
		toolJob = &attempt.jobID
	}
	id, err := r.sites.records.insert(ctx, tx, st)
	if err != nil {
		return 0, err
	}
	if attempt.enableHTTPS || attempt.httpsEmail != "" {
		if err := enqueueHTTPS(ctx, tx, &id, toolJob, st.Domain, attempt.httpsEmail, false); err != nil {
			return 0, err
		}
	}
	if toolJob != nil {
		_, err = tx.ExecContext(ctx, `UPDATE app_site_creations SET site_id = ?, state = ?, enable_https = 0, https_email = ''
			WHERE job_id = ?`, id, appCreationReady, attempt.jobID)
	} else {
		_, err = tx.ExecContext(ctx, `DELETE FROM site_creations WHERE domain = ?`, attempt.domain)
	}
	if err != nil {
		return 0, err
	}
	return id, tx.Commit()
}

// removeSiteRecord runs after the helper releases the domain's account. An
// imported site can have a leftover direct reservation from an earlier create.
func (r siteCreations) removeSiteRecord(ctx context.Context, st *Site) error {
	tx, err := r.sites.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	removed, err := r.sites.records.remove(ctx, tx, st)
	if err != nil {
		return err
	}
	if removed {
		if _, err := tx.ExecContext(ctx, `DELETE FROM site_creations WHERE domain = ?`, st.Domain); err != nil {
			return err
		}
	}
	return tx.Commit()
}
