// Package monitoring runs periodic health checks and delivers alert notifications.
package monitoring

import (
	"context"
	"crypto/tls"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"meow/internal/core/hostsecurity"
	"meow/internal/core/isolation"
	coresite "meow/internal/core/stack/site"
	"meow/internal/core/state"
	"meow/internal/panel/helper/rpc"
	"meow/internal/panel/sysinfo"
)

const (
	probeTimeout     = 10 * time.Second
	probeRedirects   = 3
	probeParallel    = 8
	globalAlertLimit = 20 // alerts (opened or recovered) sent per rolling hour
	recentClosed     = 20
)

// Check kinds.
const (
	kindHelper  = "helper"
	kindService = "service"
	kindDisk    = "disk"
	kindCert    = "cert"
	kindSite    = "site"
)

// Settings are the thresholds and timing of the checks.
type Settings struct {
	Enabled         bool `json:"enabled"`
	IntervalSeconds int  `json:"interval_seconds" validate:"min=30,max=3600"`
	Failures        int  `json:"failures" validate:"min=1,max=10"`           // consecutive failures before an incident opens
	DiskPercent     int  `json:"disk_percent" validate:"min=50,max=99"`      // sites_root usage that fails the disk check
	CertDays        int  `json:"cert_days" validate:"min=1,max=60"`          // days before expiry that fail the cert check
	CooldownMinutes int  `json:"cooldown_minutes" validate:"min=1,max=1440"` // gap between alerts of one check
}

// CheckState is the current result of one check.
type CheckState struct {
	Key         string    `json:"key"`
	Kind        string    `json:"kind"`
	Name        string    `json:"name"`
	Status      string    `json:"status"` // ok | failing | unknown
	Since       time.Time `json:"since"`
	LastChecked time.Time `json:"last_checked"`
	Error       string    `json:"error"` // fixed token, "" when ok

	fails     int
	lastAlert int64
}

// Incident is one failing period of a check. Message is a fixed template.
type Incident struct {
	ID       int64      `json:"id"`
	Key      string     `json:"key"`
	Message  string     `json:"message"`
	OpenedAt time.Time  `json:"opened_at"`
	ClosedAt *time.Time `json:"closed_at"`
}

// Event is what channels deliver. Text never includes helper or remote error text.
type Event struct {
	Event   string // opened | resolved | test
	Key     string
	Status  string // failing | ok
	Message string
	TS      time.Time
}

// result is one check's outcome in a pass. unknown = could not be determined.
type result struct {
	key, kind, name string
	ok, unknown     bool
	err             string
}

// HelperClient queries certificate and service state from the privileged helper.
type HelperClient interface {
	CertList(ctx context.Context) (rpc.CertListResult, error)
	PHPList(ctx context.Context) (rpc.PHPListResult, error)
	PHPListScoped(ctx context.Context, args rpc.PHPListArgs) (rpc.PHPListResult, error)
	SvcControl(ctx context.Context, args rpc.SvcControlArgs) (rpc.SvcControlResult, error)
	SecurityNFT(ctx context.Context) (hostsecurity.NFTStatus, error)
	ClamAV(ctx context.Context) (hostsecurity.ClamAVStatus, error)
}

// DiskFunc returns total and free bytes for the monitored filesystem.
type DiskFunc func() (total, free uint64, err error)

// NowFunc returns the current time.
type NowFunc func() time.Time

// AlertNotifier delivers monitoring events to configured notification channels
// and reports how many channels are currently enabled.
type AlertNotifier interface {
	Notify(ctx context.Context, ev Event) bool
	EnabledCount() (int, error)
}

// MonitorOptions configures optional dependencies for NewMonitorWith.
type MonitorOptions struct {
	Now            NowFunc
	Disk           DiskFunc
	ProbeTransport http.RoundTripper
}

// Monitor runs the checks, keeps their state and sends alerts.
type Monitor struct {
	db       *sql.DB
	h        HelperClient
	env      *state.Env
	now      NowFunc
	notifier AlertNotifier

	disk  DiskFunc // sites_root filesystem
	probe *http.Client

	mu   sync.Mutex // one pass at a time
	sent []time.Time
}

// NewMonitor builds the monitor. notifier delivers alerts (nil disables outbound alerts).
func NewMonitor(db *sql.DB, h HelperClient, e *state.Env, notifier AlertNotifier, now NowFunc) *Monitor {
	return NewMonitorWith(db, h, e, notifier, MonitorOptions{Now: now})
}

// NewMonitorWith builds the monitor with optional dependency overrides.
func NewMonitorWith(db *sql.DB, h HelperClient, e *state.Env, notifier AlertNotifier, opts MonitorOptions) *Monitor {
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	disk := opts.Disk
	if disk == nil {
		disk = func() (uint64, uint64, error) { return sysinfo.DiskUsage(isolation.Home("")) }
	}
	return &Monitor{
		db:       db,
		h:        h,
		env:      e,
		now:      now,
		notifier: notifier,
		disk:     disk,
		probe:    newProbeClient(opts.ProbeTransport),
	}
}

// newProbeClient never follows a redirect off the probed host and gives up after probeRedirects.
func newProbeClient(rt http.RoundTripper) *http.Client {
	if rt == nil {
		rt = &http.Transport{Proxy: nil, TLSHandshakeTimeout: probeTimeout, DisableKeepAlives: true}
	}
	return &http.Client{Transport: rt, Timeout: probeTimeout, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if req.URL.Hostname() != via[0].URL.Hostname() {
			return http.ErrUseLastResponse
		}
		if len(via) > probeRedirects {
			return errTooManyRedirects
		}
		return nil
	}}
}

var errTooManyRedirects = errors.New("too many redirects")

// ---- settings ----

// Settings returns the current monitoring thresholds and timing.
func (m *Monitor) Settings() Settings {
	s := Settings{Enabled: true, IntervalSeconds: 60, Failures: 2, DiskPercent: 85, CertDays: 14, CooldownMinutes: 60}
	var en int
	err := m.db.QueryRow(`SELECT enabled, interval_seconds, failures, disk_percent, cert_days, cooldown_minutes FROM monitoring_settings WHERE id = 1`).
		Scan(&en, &s.IntervalSeconds, &s.Failures, &s.DiskPercent, &s.CertDays, &s.CooldownMinutes)
	if err != nil {
		log.Printf("monitor: settings: %v", err)
		return s
	}
	s.Enabled = en != 0
	return s
}

// UpdateSettings persists new monitoring thresholds and returns the stored settings.
func (m *Monitor) UpdateSettings(in Settings) (Settings, error) {
	if _, err := m.db.Exec(`UPDATE monitoring_settings SET enabled = ?, interval_seconds = ?, failures = ?, disk_percent = ?, cert_days = ?, cooldown_minutes = ? WHERE id = 1`,
		in.Enabled, in.IntervalSeconds, in.Failures, in.DiskPercent, in.CertDays, in.CooldownMinutes); err != nil {
		return Settings{}, err
	}
	return m.Settings(), nil
}

// ---- scheduler ----

// RunScheduler runs a pass at start and then whenever the configured interval
// has elapsed, checking every tick, until ctx ends.
func (m *Monitor) RunScheduler(ctx context.Context, tick time.Duration) {
	t := time.NewTicker(tick)
	defer t.Stop()
	var last time.Time
	for {
		if s := m.Settings(); s.Enabled && m.now().Sub(last) >= time.Duration(s.IntervalSeconds)*time.Second {
			last = m.now()
			m.RunOnce(ctx)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// RunOnce runs every check once and applies the results.
func (m *Monitor) RunOnce(ctx context.Context) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.Settings()
	results, scopes := m.collect(ctx, s)
	if ctx.Err() != nil {
		return
	}
	m.apply(ctx, s, results, scopes)
}

// managedServices resolves the managed service catalogue from live helper PHP
// inventory, falling back to env.json when the helper is unreachable or errors.
func (m *Monitor) managedServices(ctx context.Context, unreachable bool) ([]rpc.UnitInfo, bool) {
	if !unreachable && m.h != nil {
		pctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		res, err := m.h.PHPListScoped(pctx, rpc.PHPListArgs{InventoryOnly: true})
		cancel()
		var he *rpc.Error
		// An older helper can still answer the full query during a rolling update.
		if errors.As(err, &he) && he.Code == rpc.CodeInvalidArgs {
			pctx, cancel = context.WithTimeout(ctx, 15*time.Second)
			res, err = m.h.PHPList(pctx)
			cancel()
		}
		switch {
		case err != nil && isTransport(err):
			unreachable = true
		case err == nil && (res.Versions != nil || res.Available != nil):
			var db state.DB
			if m.env != nil {
				db = m.env.DB
			}
			return rpc.Services(res.Versions, db), unreachable
		}
	}
	return rpc.ServicesFromEnv(m.env), unreachable
}

// collect runs the checks. scopes lists the kinds whose result set is complete,
// so state of checks that no longer exist (removed site or certificate) is dropped.
func (m *Monitor) collect(ctx context.Context, s Settings) ([]result, []string) {
	var out []result
	unreachable := false
	scopes := []string{kindDisk, kindSite}

	out = append(out, m.diskResult(s))
	out = append(out, m.siteResults(ctx)...)

	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	certs, err := m.h.CertList(cctx)
	cancel()
	switch {
	case err == nil:
		scopes = append(scopes, kindCert)
		for _, c := range certs.Certs {
			left := c.NotAfter.Sub(m.now())
			r := result{key: kindCert + ":" + c.Domain, kind: kindCert, name: c.Domain, ok: left > time.Duration(s.CertDays)*24*time.Hour}
			switch {
			case left <= 0:
				r.err = "expired"
			case !r.ok:
				r.err = "expiring"
			}
			out = append(out, r)
		}
	case isTransport(err):
		unreachable = true
	}

	services, unreachable := m.managedServices(ctx, unreachable)
	for _, v := range services {
		r := result{key: kindService + ":" + v.Unit, kind: kindService, name: v.Name}
		if unreachable {
			r.unknown = true
			out = append(out, r)
			continue
		}
		sctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		res, err := m.h.SvcControl(sctx, rpc.SvcControlArgs{Unit: v.Unit, Op: "status"})
		cancel()
		switch {
		case err != nil && isTransport(err):
			unreachable, r.unknown = true, true
		case err != nil:
			r.unknown = true
		default:
			switch rpc.NormalizeServiceState(res.State) {
			case "active":
				r.ok = true
			case "failed":
				r.err = "failed"
			default:
				r.err = "inactive"
			}
		}
		out = append(out, r)
	}
	if !unreachable {
		sctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		nft, err := m.h.SecurityNFT(sctx)
		cancel()
		switch {
		case err != nil && isTransport(err):
			unreachable = true
		case err == nil && nft.Managed:
			r := result{key: kindService + ":nftables", kind: kindService, name: "nftables", ok: !nft.Blocked}
			if nft.Blocked {
				r.err = "blocked"
			}
			out = append(out, r)
		}
	}
	if !unreachable {
		sctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		clam, err := m.h.ClamAV(sctx)
		cancel()
		switch {
		case err != nil && isTransport(err):
			unreachable = true
		case err == nil && clam.Installed:
			r := result{key: kindService + ":clamav", kind: kindService, name: "ClamAV", ok: true}
			for _, feed := range clam.Feeds {
				if feed.Enabled && feed.Status == "failed" {
					r.ok, r.err = false, "feed_failed"
					break
				}
			}
			if r.ok {
				for _, job := range clam.Jobs {
					if job.State == "failed" || job.State == "interrupted" {
						r.ok, r.err = false, "failed"
						break
					}
				}
			}
			out = append(out, r)
		}
	}
	scopes = append(scopes, kindService)
	h := result{key: kindHelper, kind: kindHelper, name: "Helper", ok: !unreachable}
	if unreachable {
		h.err = "unreachable"
	}
	out = append(out, h)
	return out, append(scopes, kindHelper)
}

// isTransport: the helper could not be reached (as opposed to it answering with an error).
func isTransport(err error) bool {
	var he *rpc.Error
	return !errors.As(err, &he)
}

func (m *Monitor) diskResult(s Settings) result {
	r := result{key: kindDisk, kind: kindDisk, name: "Disk"}
	total, free, err := m.disk()
	if err != nil || total == 0 {
		r.unknown = true
		return r
	}
	pct := float64(total-min(free, total)) / float64(total) * 100
	r.ok = pct < float64(s.DiskPercent)
	if !r.ok {
		r.err = "high_usage"
	}
	return r
}

type probeSite struct {
	domain, path        string
	ssl                 bool
	httpPort, httpsPort int
}

func (m *Monitor) siteResults(ctx context.Context) []result {
	rows, err := m.db.Query(`SELECT domain, ssl, monitor_path, http_port, https_port FROM sites WHERE monitor = 1 AND status = 'active' ORDER BY domain`)
	if err != nil {
		log.Printf("monitor: sites: %v", err)
		return nil
	}
	var sites []probeSite
	for rows.Next() {
		var p probeSite
		if err := rows.Scan(&p.domain, &p.ssl, &p.path, &p.httpPort, &p.httpsPort); err == nil {
			sites = append(sites, p)
		}
	}
	rows.Close()
	out := make([]result, len(sites))
	var wg sync.WaitGroup
	sem := make(chan struct{}, probeParallel)
	for i, p := range sites {
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			e := m.probeSite(ctx, p)
			out[i] = result{key: kindSite + ":" + p.domain, kind: kindSite, name: p.domain, ok: e == "", err: e}
		}()
	}
	wg.Wait()
	return out
}

// probeSite requests the site's own registered domain (never a user-supplied
// URL) and returns "" when it answers below 500, else a fixed error token.
func (m *Monitor) probeSite(ctx context.Context, p probeSite) string {
	httpPort, httpsPort := coresite.Ports(p.httpPort, p.httpsPort)
	u := url.URL{Scheme: "http", Host: coresite.Authority(p.domain, httpPort, coresite.DefaultHTTPPort)}
	if p.ssl {
		u.Scheme = "https"
		u.Host = coresite.Authority(p.domain, httpsPort, coresite.DefaultHTTPSPort)
	}
	path, query, _ := strings.Cut(p.path, "?")
	u.Path, u.RawQuery = path, query
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return "bad_request"
	}
	req.Header.Set("User-Agent", "meow-panel-monitor")
	res, err := m.probe.Do(req)
	if err != nil {
		var ce *tls.CertificateVerificationError
		var ne net.Error
		switch {
		case errors.Is(err, errTooManyRedirects):
			return "too_many_redirects"
		case errors.As(err, &ce), strings.Contains(err.Error(), "tls:"), strings.Contains(err.Error(), "x509:"):
			return "tls_error"
		case errors.As(err, &ne) && ne.Timeout(), errors.Is(err, context.DeadlineExceeded):
			return "timeout"
		}
		return "connect_failed"
	}
	res.Body.Close()
	if res.StatusCode >= 500 {
		return "status_5xx"
	}
	return ""
}

// ---- state machine ----

func (m *Monitor) apply(ctx context.Context, s Settings, results []result, scopes []string) {
	now := m.now()
	seen := map[string]bool{}
	for _, r := range results {
		seen[r.key] = true
		m.applyOne(ctx, s, r, now)
	}
	// Drop checks that no longer exist (silently: nothing is down, it is gone).
	rows, err := m.db.Query(`SELECT key, kind FROM check_state`)
	if err != nil {
		return
	}
	var gone []string
	for rows.Next() {
		var k, kind string
		if rows.Scan(&k, &kind) == nil && !seen[k] && contains(scopes, kind) {
			gone = append(gone, k)
		}
	}
	rows.Close()
	for _, k := range gone {
		m.db.Exec(`UPDATE incidents SET closed_at = ? WHERE key = ? AND closed_at IS NULL`, now.Unix(), k)
		m.db.Exec(`DELETE FROM check_state WHERE key = ?`, k)
	}
}

func contains(l []string, s string) bool {
	for _, v := range l {
		if v == s {
			return true
		}
	}
	return false
}

// message renders the fixed template for a check; only its name (a domain or unit label) is interpolated.
func message(kind, name string, failing bool) string {
	switch kind {
	case kindHelper:
		if failing {
			return "Privileged helper is unreachable"
		}
		return "Privileged helper is reachable again"
	case kindService:
		if failing {
			return fmt.Sprintf("Service %s is down", name)
		}
		return fmt.Sprintf("Service %s is running again", name)
	case kindDisk:
		if failing {
			return "Disk usage is above the threshold"
		}
		return "Disk usage is back below the threshold"
	case kindCert:
		if failing {
			return fmt.Sprintf("Certificate for %s is expiring or expired", name)
		}
		return fmt.Sprintf("Certificate for %s is valid again", name)
	}
	if failing {
		return fmt.Sprintf("Site %s is not responding correctly", name)
	}
	return fmt.Sprintf("Site %s is responding again", name)
}

func (m *Monitor) applyOne(ctx context.Context, s Settings, r result, now time.Time) {
	var st CheckState
	var since, checked int64
	err := m.db.QueryRow(`SELECT status, since, last_checked, last_error, fails, last_alert FROM check_state WHERE key = ?`, r.key).
		Scan(&st.Status, &since, &checked, &st.Error, &st.fails, &st.lastAlert)
	exists := err == nil
	if !exists {
		st.Status = "ok"
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		log.Printf("monitor: state %s: %v", r.key, err)
		return
	}
	ts := now.Unix()
	status, fails, errTok, sinceNew := st.Status, st.fails, st.Error, since
	var open, resolve bool
	switch {
	case r.unknown:
		if !exists || status == "ok" {
			status, errTok, sinceNew = "unknown", "", ts
		}
	case r.ok:
		fails, errTok = 0, ""
		if status != "ok" {
			resolve = status == "failing"
			status, sinceNew = "ok", ts
		}
	default:
		fails++
		errTok = r.err
		if status != "failing" && fails >= s.Failures {
			open = true
			status, sinceNew = "failing", ts
		}
	}
	if !exists {
		sinceNew = ts
	}
	if _, err := m.db.Exec(`INSERT INTO check_state (key, kind, name, status, since, last_checked, last_error, fails, last_alert)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, 0)
		ON CONFLICT(key) DO UPDATE SET name = excluded.name, status = excluded.status, since = excluded.since,
			last_checked = excluded.last_checked, last_error = excluded.last_error, fails = excluded.fails`,
		r.key, r.kind, r.name, status, sinceNew, ts, errTok, fails); err != nil {
		log.Printf("monitor: state %s: %v", r.key, err)
		return
	}
	switch {
	case open:
		msg := message(r.kind, r.name, true)
		res, err := m.db.Exec(`INSERT INTO incidents (key, message, opened_at) VALUES (?, ?, ?)`, r.key, msg, ts)
		if err != nil {
			log.Printf("monitor: incident %s: %v", r.key, err)
			return
		}
		id, _ := res.LastInsertId()
		cooled := now.Sub(time.Unix(st.lastAlert, 0)) >= time.Duration(s.CooldownMinutes)*time.Minute
		if cooled && m.deliver(ctx, Event{Event: "opened", Key: r.key, Status: "failing", Message: msg, TS: now}) {
			m.db.Exec(`UPDATE incidents SET notified = 1 WHERE id = ?`, id)
			m.db.Exec(`UPDATE check_state SET last_alert = ? WHERE key = ?`, ts, r.key)
		}
	case resolve:
		var id, notified int64
		if m.db.QueryRow(`SELECT id, notified FROM incidents WHERE key = ? AND closed_at IS NULL ORDER BY id DESC LIMIT 1`, r.key).Scan(&id, &notified) != nil {
			return
		}
		m.db.Exec(`UPDATE incidents SET closed_at = ? WHERE key = ? AND closed_at IS NULL`, ts, r.key)
		if notified == 1 {
			m.deliver(ctx, Event{Event: "resolved", Key: r.key, Status: "ok", Message: message(r.kind, r.name, false), TS: now})
		}
	}
}

// deliver sends ev via notifier unless the global rate limit is hit.
// It reports whether the alert was sent (to at least one channel).
func (m *Monitor) deliver(ctx context.Context, ev Event) bool {
	if m.notifier == nil {
		return false
	}
	cutoff := m.now().Add(-time.Hour)
	kept := m.sent[:0]
	for _, t := range m.sent {
		if t.After(cutoff) {
			kept = append(kept, t)
		}
	}
	m.sent = kept
	if len(m.sent) >= globalAlertLimit {
		log.Printf("monitor: alert rate limit reached, dropping %s", ev.Event)
		return false
	}
	if !m.notifier.Notify(ctx, ev) {
		return false
	}
	m.sent = append(m.sent, m.now())
	return true
}

// ---- status ----

// Status is the current monitoring overview returned by Monitor.Status.
type Status struct {
	Enabled  bool         `json:"enabled"`
	LastRun  *time.Time   `json:"last_run"`
	Checks   []CheckState `json:"checks"`
	Open     []Incident   `json:"open_incidents"`
	Recent   []Incident   `json:"recent_incidents"`
	Channels int          `json:"channels"` // enabled channels
}

func (m *Monitor) incidents(where string, limit int) ([]Incident, error) {
	rows, err := m.db.Query(`SELECT id, key, message, opened_at, closed_at FROM incidents WHERE `+where+` ORDER BY id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Incident{}
	for rows.Next() {
		var i Incident
		var o int64
		var c sql.NullInt64
		if err := rows.Scan(&i.ID, &i.Key, &i.Message, &o, &c); err != nil {
			return nil, err
		}
		i.OpenedAt = time.Unix(o, 0).UTC()
		if c.Valid {
			t := time.Unix(c.Int64, 0).UTC()
			i.ClosedAt = &t
		}
		out = append(out, i)
	}
	return out, rows.Err()
}

// Status returns current check states, open incidents, and recent closed incidents.
func (m *Monitor) Status() (Status, error) {
	resp := Status{Enabled: m.Settings().Enabled, Checks: []CheckState{}}
	rows, err := m.db.Query(`SELECT key, kind, name, status, since, last_checked, last_error FROM check_state ORDER BY
		CASE status WHEN 'failing' THEN 0 WHEN 'unknown' THEN 1 ELSE 2 END, kind, name`)
	if err != nil {
		return resp, err
	}
	var last int64
	for rows.Next() {
		var s CheckState
		var since, checked int64
		if err := rows.Scan(&s.Key, &s.Kind, &s.Name, &s.Status, &since, &checked, &s.Error); err != nil {
			rows.Close()
			return resp, err
		}
		s.Since, s.LastChecked = time.Unix(since, 0).UTC(), time.Unix(checked, 0).UTC()
		last = max(last, checked)
		resp.Checks = append(resp.Checks, s)
	}
	rows.Close()
	if last > 0 {
		t := time.Unix(last, 0).UTC()
		resp.LastRun = &t
	}
	if resp.Open, err = m.incidents("closed_at IS NULL", 200); err != nil {
		return resp, err
	}
	if resp.Recent, err = m.incidents("closed_at IS NOT NULL", recentClosed); err != nil {
		return resp, err
	}
	if m.notifier != nil {
		if n, err := m.notifier.EnabledCount(); err == nil {
			resp.Channels = n
		}
	}
	return resp, nil
}
