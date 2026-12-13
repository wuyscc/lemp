package server

import (
	"context"
	"database/sql"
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

const (
	auditUserKey   = "audit_user"
	auditDetailKey = "audit_detail"
	maxDetail      = 120
)

// auditActor names who a request acted as when requireAuth did not run (login routes), and
// attaches a short fixed-text detail. Never pass user input as detail.
func auditActor(c fiber.Ctx, u *auth.User, detail string) {
	if u != nil {
		c.Locals(auditUserKey, u)
	}
	if detail != "" {
		c.Locals(auditDetailKey, detail)
	}
}

// auditAttempt records a failed login against username only if such a user exists, so a
// password typed into the username box is never stored.
func auditAttempt(c fiber.Ctx, a *auth.Service, username, detail string) {
	u, _ := a.Lookup(username)
	auditActor(c, u, detail)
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
			pattern = "(unmatched)"
		}
		var uid, tid any
		username := ""
		if u, ok := c.Locals(userKey).(*auth.User); ok {
			uid, username = u.ID, u.Username
		} else if u, ok := c.Locals(auditUserKey).(*auth.User); ok {
			uid, username = u.ID, u.Username
		}
		if t, ok := c.Locals(tokenKey).(*auth.APIToken); ok {
			tid = t.ID
		}
		detail, _ := c.Locals(auditDetailKey).(string)
		if len(detail) > maxDetail {
			detail = detail[:maxDetail]
		}
		if _, ierr := db.Exec(`INSERT INTO audit_log (ts, user_id, username, token_id, method, path, status, ip, request_id, action, detail)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, now().Unix(), uid, username, tid, c.Method(), pattern, status, c.IP(),
			requestid.FromContext(c), actionLabel(c.Method(), pattern), detail); ierr != nil {
			log.Printf("audit: %v", ierr)
		}
		return nil
	}
}

// actionOverrides name the routes whose generated label would read badly.
var actionOverrides = map[string]string{
	"POST /api/v1/security/fail2ban/ban":         "security.fail2ban.ban",
	"POST /api/v1/security/fail2ban/unban":       "security.fail2ban.unban",
	"POST /api/v1/services/:unit/:action":        "services.control",
	"POST /api/v1/auth/login":                    "auth.login",
	"POST /api/v1/auth/login/2fa":                "auth.login.2fa",
	"POST /api/v1/auth/login/passkey/begin":      "auth.login.passkey.begin",
	"POST /api/v1/auth/login/passkey/finish":     "auth.login.passkey.finish",
	"POST /api/v1/auth/logout":                   "auth.logout",
	"POST /api/v1/auth/password":                 "auth.password.change",
	"POST /api/v1/auth/username":                 "auth.username.change",
	"POST /api/v1/auth/2fa/setup":                "auth.2fa.setup",
	"POST /api/v1/auth/2fa/enable":               "auth.2fa.enable",
	"POST /api/v1/auth/2fa/disable":              "auth.2fa.disable",
	"POST /api/v1/auth/2fa/recovery/regenerate":  "auth.2fa.recovery.regenerate",
	"POST /api/v1/auth/passkeys/register/begin":  "auth.passkeys.register.begin",
	"POST /api/v1/auth/passkeys/register/finish": "auth.passkeys.register.finish",
	"DELETE /api/v1/auth/passkeys/:id":           "auth.passkeys.delete",
	"DELETE /api/v1/security/tokens/:id":         "security.token.revoke",
	"POST /api/v1/security/tokens":               "security.token.create",
	"DELETE /api/v1/security/sessions/:id":       "security.session.revoke",
	"DELETE /api/v1/security/bans/:ip":           "security.ban.remove",
	"POST /api/v1/users":                         "users.create",
	"PATCH /api/v1/users/:id":                    "users.update",
	"DELETE /api/v1/users/:id":                   "users.delete",
	"POST /api/v1/users/:id/password":            "users.password.reset",
}

// actionLabel turns a method and route pattern into a dotted label such as "sites.files.upload"
// or "sites.update".
func actionLabel(method, pattern string) string {
	if l, ok := actionOverrides[method+" "+pattern]; ok {
		return l
	}
	rest := strings.TrimPrefix(pattern, "/api/v1/")
	var parts []string
	for _, s := range strings.Split(rest, "/") {
		if s != "" && !strings.HasPrefix(s, ":") {
			parts = append(parts, s)
		}
	}
	last := pattern[strings.LastIndex(pattern, "/")+1:]
	verb := map[string]string{"POST": "create", "PUT": "update", "PATCH": "update", "DELETE": "delete"}[method]
	if method == "POST" && strings.Contains(rest, ":") && !strings.HasPrefix(last, ":") {
		verb = "" // POST /sites/:id/files/upload: the last static segment is the verb
	}
	if verb != "" {
		parts = append(parts, verb)
	}
	return strings.Join(parts, ".")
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
