package server

import (
	"context"
	"database/sql"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/gofiber/fiber/v3/middleware/requestid"

	"meow/internal/panel/api"
	"meow/internal/panel/auth"
)

// AuditRetention is how long audit entries are kept.
const AuditRetention = 180 * 24 * time.Hour

const maxDetail = 120

// auditKey holds the request's *auditEvent in fiber's locals.
const auditKey = "audit_event"

// auditEvent is the audit record of one mutating /api/v1 request: the action
// (the route's label in routeTable), who acted, and a fixed-text detail.
// Handlers annotate it through auditOf; auditLog completes and stores it with
// auditEventFor.
type auditEvent struct {
	action string
	actor  *auth.User
	detail string
}

// fixedText is an audit detail format. Only an untyped string constant
// converts to it implicitly, so a request value cannot become a detail by
// accident; TestAuditDetailIsFixedText refuses explicit conversions.
type fixedText string

// auditArg is a value formatted into an audit detail: an id, or a string
// already checked against an allowlist. A plain string does not qualify.
type auditArg interface{ auditArg() }

// auditID is a numeric id (user, token, passkey) in an audit detail.
type auditID int64

// allowlisted is a string that has been validated against a fixed set or
// parsed into canonical form (a role, token scope, IP, jail, PHP version,
// catalog id, timezone the helper listed). Wrapping a value in it is the
// claim, made at the call site, that it is not free user input.
type allowlisted string

func (auditID) auditArg()     {}
func (allowlisted) auditArg() {}

// auditOf returns the request's audit event, creating it on first use.
func auditOf(c fiber.Ctx) *auditEvent {
	if e, ok := c.Locals(auditKey).(*auditEvent); ok {
		return e
	}
	e := &auditEvent{}
	c.Locals(auditKey, e)
	return e
}

// by names who the request acted as when requireAuth did not run (login
// routes). A nil user leaves the actor unknown.
func (e *auditEvent) by(u *auth.User) {
	if u != nil {
		e.actor = u
	}
}

// note sets the detail: a constant format and ids or allowlisted values.
func (e *auditEvent) note(format fixedText, args ...auditArg) {
	vs := make([]any, len(args))
	for i, a := range args {
		vs[i] = a
	}
	e.detail = fmt.Sprintf(string(format), vs...)
	if len(e.detail) > maxDetail {
		e.detail = e.detail[:maxDetail]
	}
}

// attemptedUser is the user a failed login named, nil if there is no such user, so a
// password typed into the username box is never stored in the audit log.
func attemptedUser(a *auth.Service, username string) *auth.User {
	u, _ := a.Lookup(username)
	return u
}

// auditEventFor is the event a request with this method and route pattern
// records: the route's routeTable label, the noted actor or else the session
// user, and the noted detail.
func auditEventFor(c fiber.Ctx, method, pattern string) auditEvent {
	e := *auditOf(c)
	e.action = auditAction(method, pattern)
	if u, ok := c.Locals(userKey).(*auth.User); ok {
		e.actor = u
	}
	return e
}

// unmatched is the stored pattern of a request no route matched.
const unmatched = "(unmatched)"

// auditAction is the stored action of a request: the label routeTable
// declares for the route. A request refused before routing by a group guard
// (csrfGuard, requireAuth: pattern "/api/v1") or matching no route has no
// entry and gets a fixed label per method. Stored labels are kept for
// AuditRetention, so changing one rewrites history (TestAuditActionLabels).
func auditAction(method, pattern string) string {
	if l := routeTable[method+" "+pattern].audit; l != "" {
		return l
	}
	prefix := "api.v1."
	if pattern == unmatched {
		prefix = unmatched + "."
	}
	return prefix + map[string]string{fiber.MethodPost: "create", fiber.MethodPut: "update", fiber.MethodPatch: "update", fiber.MethodDelete: "delete"}[method]
}

// auditLog records every mutating /api/v1 request after the handler ran, so the final status is
// known: method, route pattern (never the raw path or query), actor, ip, request id. Bodies,
// headers, cookies and tokens are never read.
func auditLog(db *sql.DB, now func() time.Time) fiber.Handler {
	return func(c fiber.Ctx) error {
		switch c.Method() {
		case fiber.MethodPost, fiber.MethodPut, fiber.MethodPatch, fiber.MethodDelete:
		default:
			return c.Next()
		}
		err := c.Next()
		if err != nil { // resolve the status the client will see
			if herr := c.App().Config().ErrorHandler(c, err); herr != nil {
				return herr
			}
		}
		status := c.Response().StatusCode()
		pattern := c.Route().Path
		if status == fiber.StatusNotFound && !strings.HasPrefix(pattern, "/api/v1/") {
			pattern = unmatched
		}
		e := auditEventFor(c, c.Method(), pattern)
		var uid, tid any
		username := ""
		if e.actor != nil {
			uid, username = e.actor.ID, e.actor.Username
		}
		if t, ok := c.Locals(tokenKey).(*auth.APIToken); ok {
			tid = t.ID
		}
		if _, ierr := db.Exec(`INSERT INTO audit_log (ts, user_id, username, token_id, method, path, status, ip, request_id, action, detail)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, now().Unix(), uid, username, tid, c.Method(), pattern, status, c.IP(),
			requestid.FromContext(c), e.action, e.detail); ierr != nil {
			log.Printf("audit: %v", ierr)
		}
		return nil
	}
}

// PruneAudit deletes entries older than retention and returns how many.
func PruneAudit(db *sql.DB, now time.Time, retention time.Duration) (int64, error) {
	res, err := db.Exec(`DELETE FROM audit_log WHERE ts < ?`, now.Add(-retention).Unix())
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// RunAuditPruner prunes at start and then every interval until ctx ends.
func RunAuditPruner(ctx context.Context, db *sql.DB, interval time.Duration, now func() time.Time) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		if n, err := PruneAudit(db, now(), AuditRetention); err != nil {
			log.Printf("audit: prune: %v", err)
		} else if n > 0 {
			log.Printf("audit: pruned %d entries", n)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

type AuditEntry struct {
	ID        int64     `json:"id"`
	TS        time.Time `json:"ts"`
	UserID    *int64    `json:"user_id"`
	Username  string    `json:"username"`
	TokenID   *int64    `json:"token_id"`
	Method    string    `json:"method"`
	Path      string    `json:"path"`
	Status    int       `json:"status"`
	IP        string    `json:"ip"`
	RequestID string    `json:"request_id"`
	Action    string    `json:"action"`
	Detail    string    `json:"detail"`
}

var (
	auditSort   = []string{"ts", "status", "method", "username", "path", "action"}
	auditFilter = []string{"user", "method", "status", "from", "to"}
)

// parseWhen reads an RFC 3339 time or a YYYY-MM-DD date (UTC).
func parseWhen(s string) (t time.Time, dateOnly bool, err error) {
	if t, err = time.Parse(time.RFC3339, s); err == nil {
		return t, false, nil
	}
	t, err = time.Parse("2006-01-02", s)
	return t, true, err
}

// statusRange reads "404" or "4xx".
func statusRange(v string) (lo, hi int, ok bool) {
	if len(v) != 3 || v[0] < '1' || v[0] > '5' {
		return 0, 0, false
	}
	if v[1:] == "xx" {
		return int(v[0]-'0') * 100, int(v[0]-'0')*100 + 99, true
	}
	n := 0
	for _, r := range v {
		if r < '0' || r > '9' {
			return 0, 0, false
		}
		n = n*10 + int(r-'0')
	}
	return n, n, true
}

func likeEscape(q string) string {
	return "%" + strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(q) + "%"
}

func listAudit(db *sql.DB) fiber.Handler {
	return func(c fiber.Ctx) error {
		q, err := api.ParseList(c, auditSort, auditFilter, "-ts")
		if err != nil {
			return err
		}
		where, args := []string{"1=1"}, []any{}
		if q.Q != "" {
			where, args = append(where, `path LIKE ? ESCAPE '\'`), append(args, likeEscape(q.Q))
		}
		if v, ok := q.Filter["user"]; ok {
			where, args = append(where, "username = ?"), append(args, v)
		}
		if v, ok := q.Filter["method"]; ok {
			v = strings.ToUpper(v)
			if v != "POST" && v != "PUT" && v != "PATCH" && v != "DELETE" {
				return api.FieldErr("filter[method]", "must be POST, PUT, PATCH or DELETE")
			}
			where, args = append(where, "method = ?"), append(args, v)
		}
		if v, ok := q.Filter["status"]; ok {
			lo, hi, ok := statusRange(v)
			if !ok {
				return api.FieldErr("filter[status]", "must be a status code (200) or class (2xx)")
			}
			where, args = append(where, "status >= ? AND status <= ?"), append(args, lo, hi)
		}
		if v, ok := q.Filter["from"]; ok {
			t, _, err := parseWhen(v)
			if err != nil {
				return api.FieldErr("filter[from]", "must be a date (2026-03-01) or RFC 3339 time")
			}
			where, args = append(where, "ts >= ?"), append(args, t.Unix())
		}
		if v, ok := q.Filter["to"]; ok {
			t, dateOnly, err := parseWhen(v)
			if err != nil {
				return api.FieldErr("filter[to]", "must be a date (2026-03-01) or RFC 3339 time")
			}
			if dateOnly { // the whole day
				t = t.Add(24*time.Hour - time.Second)
			}
			where, args = append(where, "ts <= ?"), append(args, t.Unix())
		}
		w := strings.Join(where, " AND ")
		var total int
		if err := db.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE `+w, args...).Scan(&total); err != nil {
			return err
		}
		order := q.Sort.Field // allowlisted by ParseList
		if q.Sort.Desc {
			order += " DESC"
		}
		rows, err := db.Query(`SELECT id, ts, user_id, username, token_id, method, path, status, ip, request_id, action, detail
			FROM audit_log WHERE `+w+` ORDER BY `+order+`, id DESC LIMIT ? OFFSET ?`, append(args, q.PerPage, q.Offset())...)
		if err != nil {
			return err
		}
		defer rows.Close()
		out := []AuditEntry{}
		for rows.Next() {
			var e AuditEntry
			var ts int64
			var uid, tid sql.NullInt64
			if err := rows.Scan(&e.ID, &ts, &uid, &e.Username, &tid, &e.Method, &e.Path, &e.Status, &e.IP, &e.RequestID, &e.Action, &e.Detail); err != nil {
				return err
			}
			e.TS = time.Unix(ts, 0).UTC()
			if uid.Valid {
				e.UserID = &uid.Int64
			}
			if tid.Valid {
				e.TokenID = &tid.Int64
			}
			out = append(out, e)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		return api.List(c, out, q, total)
	}
}
