package server

import (
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"
)

// auditActionLabels is the stored audit action of every mutating route.
// Audit rows keep these strings for AuditRetention, so a change here rewrites
// how history reads: edit a label only on purpose. Some read oddly
// ("system.version.check.create"); they were generated from the route
// pattern before routeTable named them and are kept as stored.
var auditActionLabels = map[string]string{
	"DELETE /api/v1/auth/passkeys/:id":              "auth.passkeys.delete",
	"DELETE /api/v1/backup-targets/:id":             "backup-targets.delete",
	"DELETE /api/v1/backups/jobs/:id":               "backups.jobs.delete",
	"DELETE /api/v1/backups/runs/:id":               "backups.runs.delete",
	"DELETE /api/v1/certificates/:domain":           "certificates.delete",
	"DELETE /api/v1/databases/:id":                  "databases.delete",
	"DELETE /api/v1/db-users/:id":                   "db-users.delete",
	"DELETE /api/v1/monitoring/channels/:id":        "monitoring.channels.delete",
	"DELETE /api/v1/php/:version":                   "php.delete",
	"DELETE /api/v1/php/:version/extensions/:ext":   "php.extensions.delete",
	"DELETE /api/v1/php/:version/packages/:package": "php.packages.delete",
	"DELETE /api/v1/security/bans/:ip":              "security.ban.remove",
	"DELETE /api/v1/security/sessions/:id":          "security.session.revoke",
	"DELETE /api/v1/security/tokens/:id":            "security.token.revoke",
	"DELETE /api/v1/sites/:id":                      "sites.delete",
	"DELETE /api/v1/sites/:id/cron/:cid":            "sites.cron.delete",
	"DELETE /api/v1/sites/:id/files":                "sites.files.delete",
	"DELETE /api/v1/sites/:id/https":                "sites.https.delete",
	"DELETE /api/v1/sites/:id/snippets/:name":       "sites.snippets.delete",
	"DELETE /api/v1/users/:id":                      "users.delete",
	"PATCH /api/v1/users/:id":                       "users.update",
	"POST /api/v1/auth/2fa/disable":                 "auth.2fa.disable",
	"POST /api/v1/auth/2fa/enable":                  "auth.2fa.enable",
	"POST /api/v1/auth/2fa/recovery/regenerate":     "auth.2fa.recovery.regenerate",
	"POST /api/v1/auth/2fa/setup":                   "auth.2fa.setup",
	"POST /api/v1/auth/login":                       "auth.login",
	"POST /api/v1/auth/login/2fa":                   "auth.login.2fa",
	"POST /api/v1/auth/login/passkey/begin":         "auth.login.passkey.begin",
	"POST /api/v1/auth/login/passkey/finish":        "auth.login.passkey.finish",
	"POST /api/v1/auth/logout":                      "auth.logout",
	"POST /api/v1/auth/passkeys/register/begin":     "auth.passkeys.register.begin",
	"POST /api/v1/auth/passkeys/register/finish":    "auth.passkeys.register.finish",
	"POST /api/v1/auth/password":                    "auth.password.change",
	"POST /api/v1/auth/username":                    "auth.username.change",
	"POST /api/v1/backup-targets":                   "backup-targets.create",
	"POST /api/v1/backup-targets/test":              "backup-targets.test.create",
	"POST /api/v1/backups/jobs":                     "backups.jobs.create",
	"POST /api/v1/backups/jobs/:id/run":             "backups.jobs.run",
	"POST /api/v1/backups/runs/:id/restore":         "backups.runs.restore",
	"POST /api/v1/certificates":                     "certificates.create",
	"POST /api/v1/certificates/:domain/renew":       "certificates.renew",
	"POST /api/v1/certificates/upload":              "certificates.upload.create",
	"POST /api/v1/databases":                        "databases.create",
	"POST /api/v1/db-server/adopt":                  "db-server.adopt.create",
	"POST /api/v1/db-server/sync":                   "db-server.sync.create",
	"PUT /api/v1/db-server/remote-access":           "db-server.remote-access.update",
	"PUT /api/v1/db-server/logging":                 "db-server.logging.update",
	"POST /api/v1/db-users":                         "db-users.create",
	"POST /api/v1/db-users/:id/password":            "db-users.password",
	"POST /api/v1/monitoring/channels":              "monitoring.channels.create",
	"POST /api/v1/monitoring/channels/:id/test":     "monitoring.channels.test",
	"POST /api/v1/nginx/files/test":                 "nginx.files.test.create",
	"POST /api/v1/nginx/snippets/preview":           "nginx.snippets.preview.create",
	"POST /api/v1/php/:version/default":             "php.default",
	"POST /api/v1/php/:version/extensions":          "php.extensions",
	"POST /api/v1/php/:version/packages":            "php.packages",
	"POST /api/v1/php/install":                      "php.install.create",
	"POST /api/v1/security/fail2ban/ban":            "security.fail2ban.ban",
	"PUT /api/v1/security/ssh":                      "security.ssh.stage",
	"PUT /api/v1/security/nftables":                 "security.nftables.stage",
	"POST /api/v1/security/change/finish":           "security.change.finish",
	"PUT /api/v1/security/probes/monitor":           "security.probes.monitor",
	"POST /api/v1/security/probes/action":           "security.probes.action",
	"PUT /api/v1/security/probes":                   "security.probes.update",
	"PUT /api/v1/security/clamav":                   "security.clamav.configure",
	"POST /api/v1/security/clamav/install":          "security.clamav.install",
	"POST /api/v1/security/clamav/update":           "security.clamav.update",
	"POST /api/v1/security/clamav/scan":             "security.clamav.scan",
	"POST /api/v1/security/fail2ban/unban":          "security.fail2ban.unban",
	"POST /api/v1/security/tokens":                  "security.token.create",
	"POST /api/v1/services/:unit/:action":           "services.control",
	"POST /api/v1/services/:unit/test":              "services.test",
	"POST /api/v1/sites":                            "sites.create",
	"POST /api/v1/sites/:id/cron":                   "sites.cron",
	"POST /api/v1/sites/:id/files/dir":              "sites.files.dir",
	"POST /api/v1/sites/:id/files/rename":           "sites.files.rename",
	"POST /api/v1/sites/:id/files/upload":           "sites.files.upload",
	"POST /api/v1/sites/:id/https":                  "sites.https",
	"POST /api/v1/sites/:id/snippets/:name/preview": "sites.snippets.preview",
	"POST /api/v1/sites/:id/vhost/reset":            "sites.vhost.reset",
	"POST /api/v1/sites/import":                     "sites.import.create",
	"POST /api/v1/system/packages/check":            "system.packages.check.create",
	"POST /api/v1/system/packages/system/check":     "system.packages.system.check.create",
	"POST /api/v1/system/packages/upgrade":          "system.packages.upgrade.create",
	"POST /api/v1/system/version/check":             "system.version.check.create",
	"POST /api/v1/system/version/update":            "system.version.update.create",
	"POST /api/v1/tools/:tool/run":                  "tools.run",
	"POST /api/v1/users":                            "users.create",
	"POST /api/v1/users/:id/password":               "users.password.reset",
	"PUT /api/v1/backup-targets/:id":                "backup-targets.update",
	"PUT /api/v1/backups/jobs/:id":                  "backups.jobs.update",
	"PUT /api/v1/db-users/:id/grants":               "db-users.grants.update",
	"PUT /api/v1/monitoring/channels/:id":           "monitoring.channels.update",
	"PUT /api/v1/monitoring/settings":               "monitoring.settings.update",
	"PUT /api/v1/nginx/files/content":               "nginx.files.content.update",
	"PUT /api/v1/php/:version/ini":                  "php.ini.update",
	"PUT /api/v1/sites/:id":                         "sites.update",
	"PUT /api/v1/sites/:id/cron/:cid":               "sites.cron.update",
	"PUT /api/v1/sites/:id/files/content":           "sites.files.content.update",
	"PUT /api/v1/sites/:id/snippets/:name":          "sites.snippets.update",
	"PUT /api/v1/sites/:id/www":                     "sites.www.update",
	"PUT /api/v1/system/timezone":                   "system.timezone.update",
	"PUT /api/v1/system/acme-email":                 "system.acme_email.update",
}

func TestAuditActionLabels(t *testing.T) {
	for key, rt := range routeTable {
		method, pattern, _ := strings.Cut(key, " ")
		want, mutating := auditActionLabels[key]
		switch {
		case !mutating && rt.audit != "":
			t.Errorf("%s: audit label %q on a route that is never audited, or missing from auditActionLabels", key, rt.audit)
		case mutating && auditAction(method, pattern) != want:
			t.Errorf("%s: audit action %q, want %q", key, auditAction(method, pattern), want)
		case mutating && rt.audit != want:
			t.Errorf("%s: routeTable label %q, want %q", key, rt.audit, want)
		}
		switch method {
		case fiber.MethodPost, fiber.MethodPut, fiber.MethodPatch, fiber.MethodDelete:
			if !mutating {
				t.Errorf("%s: mutating route missing from auditActionLabels", key)
			}
		default:
			if mutating {
				t.Errorf("%s: auditActionLabels lists a route that is never audited", key)
			}
		}
	}
	for key := range auditActionLabels {
		if _, ok := routeTable[key]; !ok {
			t.Errorf("auditActionLabels lists %s, which is not in routeTable", key)
		}
	}
}

// Requests refused by a group guard before routing, or matching no route,
// keep the labels they were stored with.
func TestAuditActionUnroutedRequests(t *testing.T) {
	for _, tc := range []struct{ method, pattern, want string }{
		{"POST", "/api/v1", "api.v1.create"},
		{"PUT", "/api/v1", "api.v1.update"},
		{"PATCH", "/api/v1", "api.v1.update"},
		{"DELETE", "/api/v1", "api.v1.delete"},
		{"POST", unmatched, "(unmatched).create"},
		{"PUT", unmatched, "(unmatched).update"},
		{"PATCH", unmatched, "(unmatched).update"},
		{"DELETE", unmatched, "(unmatched).delete"},
	} {
		if got := auditAction(tc.method, tc.pattern); got != tc.want {
			t.Errorf("%s %s: %q, want %q", tc.method, tc.pattern, got, tc.want)
		}
	}
	se := newSiteEnv(t)
	for _, tc := range []struct {
		method, url, cookie string
		csrf                bool
		path, action        string
	}{
		{"POST", "/api/v1/nope", "", true, "/api/v1", "api.v1.create"},       // requireAuth
		{"POST", "/api/v1/sites", se.tok, false, "/api/v1", "api.v1.create"}, // csrfGuard
		{"DELETE", "/api/v1/nope", se.tok, true, unmatched, "(unmatched).delete"},
		{"PUT", "/api/v1/sites", se.tok, true, unmatched, "(unmatched).update"},
	} {
		do(t, se.app, tc.method, tc.url, "{}", tc.cookie, tc.csrf)
		var path, action string
		if err := se.db.QueryRow(`SELECT path, action FROM audit_log ORDER BY id DESC LIMIT 1`).Scan(&path, &action); err != nil {
			t.Fatal(err)
		}
		if path != tc.path || action != tc.action {
			t.Errorf("%s %s: stored %q %q, want %q %q", tc.method, tc.url, path, action, tc.path, tc.action)
		}
	}
}

func TestAuditNote(t *testing.T) {
	var e auditEvent
	e.note("user %d (%s)", auditID(7), allowlisted("viewer"))
	if e.detail != "user 7 (viewer)" {
		t.Errorf("detail %q", e.detail)
	}
	e.note("tool %s", allowlisted(strings.Repeat("x", 200)))
	if len(e.detail) != maxDetail {
		t.Errorf("detail not capped: %d bytes", len(e.detail))
	}
}

// An audit detail format is a constant: no production code converts a
// value to fixedText, so request input can reach a detail only as an
// auditID or an allowlisted value.
func TestAuditDetailIsFixedText(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(f, func(n ast.Node) bool {
			if call, ok := n.(*ast.CallExpr); ok {
				if id, ok := call.Fun.(*ast.Ident); ok && id.Name == "fixedText" {
					t.Errorf("%s: conversion to fixedText; a detail format must be a constant", fset.Position(call.Pos()))
				}
			}
			return true
		})
	}
}

// allowlistedSites is every allowlisted(...) call in the package, keyed
// "file: argument", with how often it appears and why the value is not free
// user input. A new call site fails TestAllowlistedCallSites until it is
// listed here, so wrapping a value is a reviewed decision.
var allowlistedSites = map[string]struct {
	count int
	why   string
}{
	"php.go: in.Version":             {1, "php.ValidVersion accepted it"},
	"php.go: ver":                    {2, "s.phpVersion found it among the installed versions"},
	"security.go: t.Scope":           {1, "bound with a oneof=read write validation"},
	"security.go: ip":                {1, "net.ParseIP accepted it"},
	"hostsecurity.go: args.Jail":     {1, "fail2ban.Validate accepted the jail"},
	"hostsecurity.go: addr.String()": {1, "the canonical form of the IP fail2ban.Validate parsed"},
	"packages.go: in.Scope":          {1, "bound with a oneof validation"},
	"timezone.go: info.Zone":         {1, "the zone the helper set, one it lists"},
	"users.go: u.Role":               {1, "the role CreateUser stored"},
	"users.go: string(*in.Role)":     {3, "the role SetRole accepted"},
	"tools.go: id":                   {1, "a catalog id"},
}

// requestAccessors are fiber.Ctx methods that return raw request input.
var requestAccessors = map[string]bool{
	"Params": true, "Query": true, "FormValue": true, "Get": true, "Cookies": true,
	"Body": true, "BodyRaw": true, "Queries": true, "Hostname": true, "Host": true,
	"OriginalURL": true, "Path": true,
}

// TestAllowlistedCallSites refuses allowlisted(...) around a request accessor
// (c.Params, c.Query, ...) and any call site not in allowlistedSites.
func TestAllowlistedCallSites(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	got := map[string]int{}
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || len(call.Args) != 1 {
				return true
			}
			if id, ok := call.Fun.(*ast.Ident); !ok || id.Name != "allowlisted" {
				return true
			}
			var b strings.Builder
			if err := printer.Fprint(&b, fset, call.Args[0]); err != nil {
				t.Fatal(err)
			}
			got[name+": "+b.String()]++
			ast.Inspect(call.Args[0], func(n ast.Node) bool {
				if c, ok := n.(*ast.CallExpr); ok {
					if sel, ok := c.Fun.(*ast.SelectorExpr); ok && requestAccessors[sel.Sel.Name] {
						t.Errorf("%s: allowlisted around request input %s; validate it into a variable first", fset.Position(call.Pos()), b.String())
					}
				}
				return true
			})
			return true
		})
	}
	for k, n := range got {
		if want, ok := allowlistedSites[k]; !ok || want.count != n {
			t.Errorf("allowlisted call site %q (x%d) is not in allowlistedSites (or its count changed); list it with why the value is not free input", k, n)
		}
	}
	for k := range allowlistedSites {
		if got[k] == 0 {
			t.Errorf("allowlistedSites lists %q but no such call exists; remove it", k)
		}
	}
}
