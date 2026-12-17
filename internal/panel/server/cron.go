package server

import (
	"context"
	"database/sql"
	"path"
	"strconv"
	"time"

	"github.com/gofiber/fiber/v3"

	"meow/internal/core/stack/siteschedule"
	"meow/internal/panel/api"
	"meow/internal/panel/auth"
	"meow/internal/panel/helper/rpc"
	"meow/internal/panel/txplan"
)

// CronEntry is one scheduled job of a site. Command is what cron runs, shown
// read-only; it is built by the helper from Kind and Script, never stored.
type CronEntry struct {
	ID        int64     `json:"id"`
	Schedule  string    `json:"schedule"`
	Kind      string    `json:"kind"` // php | artisan
	Script    string    `json:"script"`
	Enabled   bool      `json:"enabled"`
	Command   string    `json:"command"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

type cronReq struct {
	Schedule string `json:"schedule" validate:"required,cron_schedule"`
	Kind     string `json:"kind" validate:"required,oneof=php artisan"`
	Script   string `json:"script" validate:"cron_script"` // php: required; artisan: must be empty
	Enabled  *bool  `json:"enabled"`                       // nil = enabled
}

// siteSchedules owns per-site cron_entries and synchronizes /etc/cron.d files
// with the helper under the panel site mutex.
type siteSchedules struct {
	records *siteRecords
	db      *sql.DB
	h       *rpc.Client
	php     *phpRuntime
}

func newSiteSchedules(records *siteRecords, db *sql.DB, h *rpc.Client, php *phpRuntime) *siteSchedules {
	return &siteSchedules{records: records, db: db, h: h, php: php}
}

func (s *siteSchedules) load(site *Site) ([]CronEntry, error) {
	rows, err := s.db.Query(`SELECT id, schedule, kind, script, enabled, created_at, updated_at
		FROM cron_entries WHERE site_id = ? ORDER BY id`, site.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []CronEntry{}
	for rows.Next() {
		var e CronEntry
		var en int
		var created, updated int64
		if err := rows.Scan(&e.ID, &e.Schedule, &e.Kind, &e.Script, &en, &created, &updated); err != nil {
			return nil, err
		}
		e.Enabled = en != 0
		e.CreatedAt, e.UpdatedAt = time.Unix(created, 0).UTC(), time.Unix(updated, 0).UTC()
		e.Command = s.command(site, e)
		out = append(out, e)
	}
	return out, rows.Err()
}

func (s *siteSchedules) command(site *Site, e CronEntry) string {
	dir := site.Dir
	if dir == "" {
		dir = path.Join("/meow", site.Domain)
	}
	return siteschedule.Command(s.php.phpBin(site.PHPVersion), path.Join(dir, "public_html"), siteschedule.Entry{Kind: e.Kind, Script: e.Script})
}

func (s *siteSchedules) write(ctx context.Context, site *Site, entries []CronEntry) error {
	es := make([]rpc.CronEntry, 0, len(entries))
	for _, e := range entries {
		es = append(es, rpc.CronEntry{Schedule: e.Schedule, Kind: e.Kind, Script: e.Script, Enabled: e.Enabled})
	}
	return s.h.CronWrite(ctx, rpc.CronWriteArgs{Domain: site.Domain, HostID: site.hostID, PHP: site.PHPVersion, Entries: es})
}

// siteToWrite is called under the panel site mutex, shared with settings and removal.
func (s *siteSchedules) siteToWrite(u *auth.User, id string) (*Site, error) {
	st, err := s.records.find(u, id)
	if err != nil {
		return nil, err
	}
	return st, st.checkMutable()
}

func (s *siteSchedules) list(u *auth.User, siteID string) ([]CronEntry, error) {
	st, err := s.records.find(u, siteID)
	if err != nil {
		return nil, err
	}
	return s.load(st)
}

func (s *siteSchedules) findEntry(st *Site, id int64) (CronEntry, error) {
	es, err := s.load(st)
	if err != nil {
		return CronEntry{}, err
	}
	for _, e := range es {
		if e.ID == id {
			return e, nil
		}
	}
	return CronEntry{}, api.Err(fiber.StatusNotFound, "not_found", "cron entry not found")
}

func (s *siteSchedules) mutate(u *auth.User, siteID string, prepare func(st *Site, cur []CronEntry) (next []CronEntry, dbOp func(*sql.DB) (int64, error), err error)) (CronEntry, error) {
	return mutateSites(s.records, func(ctx context.Context) (CronEntry, error) {
		st, err := s.siteToWrite(u, siteID)
		if err != nil {
			return CronEntry{}, err
		}
		cur, err := s.load(st)
		if err != nil {
			return CronEntry{}, err
		}
		next, dbOp, err := prepare(st, cur)
		if err != nil {
			return CronEntry{}, err
		}
		var rowID int64
		plan := txplan.NewPlan(ctx, cronErr, unfinishedNote)
		plan.Call("write cron "+st.Domain,
			func(ctx context.Context) error { return s.write(ctx, st, next) },
			func(ctx context.Context) error { return s.write(ctx, st, cur) })
		plan.Do("save cron entry", func() error {
			var err error
			rowID, err = dbOp(s.db)
			return err
		}, nil)
		if err := plan.Run(); err != nil {
			return CronEntry{}, err
		}
		if rowID == 0 {
			return CronEntry{}, nil
		}
		return s.findEntry(st, rowID)
	})
}

func (s *siteSchedules) create(u *auth.User, siteID string, e CronEntry) (CronEntry, error) {
	return s.mutate(u, siteID, func(st *Site, cur []CronEntry) ([]CronEntry, func(*sql.DB) (int64, error), error) {
		if len(cur) >= rpc.MaxCronEntries {
			return nil, nil, api.Err(fiber.StatusUnprocessableEntity, "too_many", "a site can have at most "+strconv.Itoa(rpc.MaxCronEntries)+" cron entries")
		}
		next := append(append([]CronEntry(nil), cur...), e)
		dbOp := func(db *sql.DB) (int64, error) {
			now := time.Now().Unix()
			res, err := db.Exec(`INSERT INTO cron_entries (site_id, schedule, kind, script, enabled, created_at, updated_at)
				VALUES (?, ?, ?, ?, ?, ?, ?)`, st.ID, e.Schedule, e.Kind, e.Script, e.Enabled, now, now)
			if err != nil {
				return 0, err
			}
			return res.LastInsertId()
		}
		return next, dbOp, nil
	})
}

func (s *siteSchedules) update(u *auth.User, siteID string, cid int64, e CronEntry) (CronEntry, error) {
	return s.mutate(u, siteID, func(st *Site, cur []CronEntry) ([]CronEntry, func(*sql.DB) (int64, error), error) {
		next, found := make([]CronEntry, 0, len(cur)), false
		for _, x := range cur {
			if x.ID == cid {
				found = true
				x.Schedule, x.Kind, x.Script, x.Enabled = e.Schedule, e.Kind, e.Script, e.Enabled
			}
			next = append(next, x)
		}
		if !found {
			return nil, nil, api.Err(fiber.StatusNotFound, "not_found", "cron entry not found")
		}
		dbOp := func(db *sql.DB) (int64, error) {
			_, err := db.Exec(`UPDATE cron_entries SET schedule = ?, kind = ?, script = ?, enabled = ?, updated_at = ?
				WHERE id = ? AND site_id = ?`, e.Schedule, e.Kind, e.Script, e.Enabled, time.Now().Unix(), cid, st.ID)
			return cid, err
		}
		return next, dbOp, nil
	})
}

func (s *siteSchedules) remove(u *auth.User, siteID string, cid int64) error {
	_, err := s.mutate(u, siteID, func(st *Site, cur []CronEntry) ([]CronEntry, func(*sql.DB) (int64, error), error) {
		next, found := make([]CronEntry, 0, len(cur)), false
		for _, x := range cur {
			if x.ID == cid {
				found = true
				continue
			}
			next = append(next, x)
		}
		if !found {
			return nil, nil, api.Err(fiber.StatusNotFound, "not_found", "cron entry not found")
		}
		dbOp := func(db *sql.DB) (int64, error) {
			_, err := db.Exec(`DELETE FROM cron_entries WHERE id = ? AND site_id = ?`, cid, st.ID)
			return 0, err
		}
		return next, dbOp, nil
	})
	return err
}

// build turns a request into an entry (ID and timestamps are the caller's).
func cronBuild(in cronReq) (CronEntry, error) {
	en := true
	if in.Enabled != nil {
		en = *in.Enabled
	}
	e := CronEntry{Schedule: in.Schedule, Kind: in.Kind, Script: in.Script, Enabled: en}
	switch {
	case in.Kind == rpc.CronPHP && in.Script == "":
		return e, api.FieldErr("script", "is required for a PHP script")
	case in.Kind == rpc.CronArtisan && in.Script != "":
		return e, api.FieldErr("script", "must be empty for Laravel schedule:run")
	}
	return e, nil
}

func cronID(c fiber.Ctx) (int64, error) {
	n, err := strconv.ParseInt(c.Params("cid"), 10, 64)
	if err != nil {
		return 0, api.Err(fiber.StatusNotFound, "not_found", "cron entry not found")
	}
	return n, nil
}

// cronHandler is the thin Fiber HTTP adapter over siteSchedules.
type cronHandler struct {
	schedules *siteSchedules
}

func (h *cronHandler) list(c fiber.Ctx) error {
	es, err := h.schedules.list(actingUser(c), c.Params("id"))
	if err != nil {
		return err
	}
	return api.OK(c, es)
}

func (h *cronHandler) create(c fiber.Ctx) error {
	in, err := api.Bind[cronReq](c)
	if err != nil {
		return err
	}
	e, err := cronBuild(in)
	if err != nil {
		return err
	}
	created, err := h.schedules.create(actingUser(c), c.Params("id"), e)
	if err != nil {
		return err
	}
	return c.Status(fiber.StatusCreated).JSON(api.Envelope{Data: created})
}

func (h *cronHandler) update(c fiber.Ctx) error {
	cid, err := cronID(c)
	if err != nil {
		return err
	}
	in, err := api.Bind[cronReq](c)
	if err != nil {
		return err
	}
	e, err := cronBuild(in)
	if err != nil {
		return err
	}
	updated, err := h.schedules.update(actingUser(c), c.Params("id"), cid, e)
	if err != nil {
		return err
	}
	return api.OK(c, updated)
}

func (h *cronHandler) remove(c fiber.Ctx) error {
	cid, err := cronID(c)
	if err != nil {
		return err
	}
	if err := h.schedules.remove(actingUser(c), c.Params("id"), cid); err != nil {
		return err
	}
	return api.OK(c, fiber.Map{})
}
