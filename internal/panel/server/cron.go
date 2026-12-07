package server

import (
	"context"
	"database/sql"
	"errors"
	"log"
	"strconv"
	"sync"
	"time"

	"github.com/gofiber/fiber/v3"

	"meow/internal/panel/api"
	"meow/internal/panel/helper"
)

func init() {
	api.Register("cron_schedule", helper.ValidCronSchedule, "must be five numeric cron fields or @hourly, @daily, @weekly, @monthly, @yearly")
	api.Register("cron_script", func(s string) bool { return s == "" || helper.ValidCronScript(s) },
		"must be a .php path inside the site (letters, digits, '.', '_' and '-' folders, up to 8 levels)")
}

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

type cronJobs struct {
	sites *sites
	h     Helper
	mu    sync.Mutex // serialises mutations so DB and cron file stay in step
}

func (cj *cronJobs) load(site *Site) ([]CronEntry, error) {
	rows, err := cj.sites.db.Query(`SELECT id, schedule, kind, script, enabled, created_at, updated_at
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
		e.Command = cj.command(site, e)
		out = append(out, e)
	}
	return out, rows.Err()
}

func (cj *cronJobs) command(site *Site, e CronEntry) string {
	return helper.CronCommand(cj.sites.env.SitesRoot, site.Domain, helper.CronEntry{Kind: e.Kind, Script: e.Script})
}

// push renders the site's cron file from entries (none removes it).
func (cj *cronJobs) push(ctx context.Context, site *Site, entries []CronEntry) error {
	es := make([]helper.CronEntry, 0, len(entries))
	for _, e := range entries {
		es = append(es, helper.CronEntry{Schedule: e.Schedule, Kind: e.Kind, Script: e.Script, Enabled: e.Enabled})
	}
	if err := cj.h.Call(ctx, helper.ActionCronWrite, helper.CronWriteArgs{Domain: site.Domain, Entries: es}, nil); err != nil {
		return cronErr(err)
	}
	return nil
}

// revert restores the cron file to entries after a failed DB write.
func (cj *cronJobs) revert(ctx context.Context, site *Site, entries []CronEntry) {
	if err := cj.push(ctx, site, entries); err != nil {
		log.Printf("cron: revert failed: %v", err)
	}
}

func cronErr(err error) error {
	var he *helper.Error
	if errors.As(err, &he) && he.Code == helper.CodeInvalidArgs {
		log.Printf("cron: helper rejected: %s", he.Message)
		return api.Err(fiber.StatusUnprocessableEntity, "helper_rejected", "the helper rejected the cron entry")
	}
	return helperErr(err)
}

// build turns a request into an entry (ID and timestamps are the caller's).
func cronBuild(in cronReq) (CronEntry, error) {
	e := CronEntry{Schedule: in.Schedule, Kind: in.Kind, Script: in.Script, Enabled: in.Enabled == nil || *in.Enabled}
	switch {
	case in.Kind == helper.CronPHP && in.Script == "":
		return e, queryErr("script", "is required for a PHP script")
	case in.Kind == helper.CronArtisan && in.Script != "":
		return e, queryErr("script", "must be empty for Laravel schedule:run")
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

func (cj *cronJobs) list(c fiber.Ctx) error {
	st, err := cj.sites.get(c.Params("id"))
	if err != nil {
		return err
	}
	es, err := cj.load(st)
	if err != nil {
		return err
	}
	return api.OK(c, es)
}

func (cj *cronJobs) create(c fiber.Ctx) error {
	in, err := api.Bind[cronReq](c)
	if err != nil {
		return err
	}
	e, err := cronBuild(in)
	if err != nil {
		return err
	}
	cj.mu.Lock()
	defer cj.mu.Unlock()
	st, err := cj.sites.get(c.Params("id"))
	if err != nil {
		return err
	}
	cur, err := cj.load(st)
	if err != nil {
		return err
	}
	if len(cur) >= helper.MaxCronEntries {
		return api.Err(fiber.StatusUnprocessableEntity, "too_many", "a site can have at most "+strconv.Itoa(helper.MaxCronEntries)+" cron entries")
	}
	ctx, cancel := context.WithTimeout(context.Background(), helperTimeout)
	defer cancel()
	if err := cj.push(ctx, st, append(cur, e)); err != nil {
		return err
	}
	now := time.Now().Unix()
	res, err := cj.sites.db.Exec(`INSERT INTO cron_entries (site_id, schedule, kind, script, enabled, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)`, st.ID, e.Schedule, e.Kind, e.Script, e.Enabled, now, now)
	if err != nil {
		cj.revert(ctx, st, cur)
		return err
	}
	id, _ := res.LastInsertId()
	return cj.respond(c, st, id, fiber.StatusCreated)
}

func (cj *cronJobs) respond(c fiber.Ctx, st *Site, id int64, status int) error {
	es, err := cj.load(st)
	if err != nil {
		return err
	}
	for _, e := range es {
		if e.ID == id {
			return c.Status(status).JSON(api.Envelope{Data: e})
		}
	}
	return api.Err(fiber.StatusNotFound, "not_found", "cron entry not found")
}

func (cj *cronJobs) update(c fiber.Ctx) error {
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
	cj.mu.Lock()
	defer cj.mu.Unlock()
	st, err := cj.sites.get(c.Params("id"))
	if err != nil {
		return err
	}
	cur, err := cj.load(st)
	if err != nil {
		return err
	}
	next, found := make([]CronEntry, 0, len(cur)), false
	for _, x := range cur {
		if x.ID == cid {
			found = true
			x.Schedule, x.Kind, x.Script, x.Enabled = e.Schedule, e.Kind, e.Script, e.Enabled
		}
		next = append(next, x)
	}
	if !found {
		return api.Err(fiber.StatusNotFound, "not_found", "cron entry not found")
	}
	ctx, cancel := context.WithTimeout(context.Background(), helperTimeout)
	defer cancel()
	if err := cj.push(ctx, st, next); err != nil {
		return err
	}
	if _, err := cj.sites.db.Exec(`UPDATE cron_entries SET schedule = ?, kind = ?, script = ?, enabled = ?, updated_at = ?
		WHERE id = ? AND site_id = ?`, e.Schedule, e.Kind, e.Script, e.Enabled, time.Now().Unix(), cid, st.ID); err != nil {
		cj.revert(ctx, st, cur)
		return err
	}
	return cj.respond(c, st, cid, fiber.StatusOK)
}

func (cj *cronJobs) remove(c fiber.Ctx) error {
	cid, err := cronID(c)
	if err != nil {
		return err
	}
	cj.mu.Lock()
	defer cj.mu.Unlock()
	st, err := cj.sites.get(c.Params("id"))
	if err != nil {
		return err
	}
	cur, err := cj.load(st)
	if err != nil {
		return err
	}
	next, found := make([]CronEntry, 0, len(cur)), false
	for _, x := range cur {
		if x.ID == cid {
			found = true
			continue
		}
		next = append(next, x)
	}
	if !found {
		return api.Err(fiber.StatusNotFound, "not_found", "cron entry not found")
	}
	ctx, cancel := context.WithTimeout(context.Background(), helperTimeout)
	defer cancel()
	if err := cj.push(ctx, st, next); err != nil {
		return err
	}
	if _, err := cj.sites.db.Exec(`DELETE FROM cron_entries WHERE id = ? AND site_id = ?`, cid, st.ID); err != nil {
		cj.revert(ctx, st, cur)
		return err
	}
	return api.OK(c, fiber.Map{})
}

func cronCount(db *sql.DB, siteID int64) int {
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM cron_entries WHERE site_id = ?`, siteID).Scan(&n); err != nil {
		return 0
	}
	return n
}

// dropCron removes the cron file of a deleted site (its rows went with it via
// ON DELETE CASCADE). Best effort: the site is already gone.
func dropCron(ctx context.Context, h Helper, site *Site) {
	if err := h.Call(ctx, helper.ActionCronWrite, helper.CronWriteArgs{Domain: site.Domain}, nil); err != nil {
		log.Printf("cron: remove file for %s: %v", site.Domain, err)
	}
}
