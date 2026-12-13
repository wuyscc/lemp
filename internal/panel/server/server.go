// Package server builds the Fiber app and mounts versioned routes.
package server

import (
	"context"
	"database/sql"
	"io/fs"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/gofiber/fiber/v3/middleware/recover"
	"github.com/gofiber/fiber/v3/middleware/requestid"

	"meow/internal/core/isolation"
	"meow/internal/core/secrets"
	"meow/internal/core/state"
	"meow/internal/panel/api"
	"meow/internal/panel/auth"
	"meow/internal/panel/backups"
	"meow/internal/panel/helper/rpc"
	"meow/internal/panel/monitoring"
	"meow/internal/panel/sysinfo"
	"meow/web"
)

// Option customises New.
type Option func(*options)

type options struct {
	sealer      *secrets.Sealer
	backups     *backups.Backups
	monitor     *monitoring.Monitor
	notifier    *monitoring.Notifier
	httpsWorker context.Context
}

// WithSealer sets the secrets sealer shared across auth, backups and monitoring.
// Without it New uses a sealer with no key path (encryption unavailable).
func WithSealer(s *secrets.Sealer) Option { return func(o *options) { o.sealer = s } }

// WithBackups uses b (also run by the caller's scheduler) for /api/v1/backups.
// Without it New builds one using the shared sealer and the system clock.
func WithBackups(b *backups.Backups) Option { return func(o *options) { o.backups = b } }

// WithMonitor uses m (also run by the caller's scheduler) for /api/v1/monitoring.
// Without it New builds one using the notifier and the system clock.
func WithMonitor(m *monitoring.Monitor) Option { return func(o *options) { o.monitor = m } }

// WithNotifier uses n for /api/v1/monitoring/channels and alert delivery.
// Without it New builds one using the shared sealer and the system clock.
func WithNotifier(n *monitoring.Notifier) Option { return func(o *options) { o.notifier = n } }

// WithHTTPSWorker runs application site registration and HTTPS setup until ctx is cancelled.
func WithHTTPSWorker(ctx context.Context) Option { return func(o *options) { o.httpsWorker = ctx } }

// New builds the app. db holds panel state (sites, database registry); h is the root helper client.
func New(a *auth.Service, e *state.Env, db *sql.DB, h *rpc.Client, opts ...Option) *fiber.App {
	var o options
	for _, f := range opts {
		f(&o)
	}
	if o.sealer == nil {
		o.sealer = &secrets.Sealer{}
	}
	if o.backups == nil {
		o.backups = backups.NewBackups(db, h, o.sealer, time.Now)
	}
	if o.notifier == nil {
		o.notifier = monitoring.NewNotifier(db, o.sealer, time.Now)
	}
	if o.monitor == nil {
		o.monitor = monitoring.NewMonitor(db, h, e, o.notifier, time.Now)
	}
	a.UseSealer(o.sealer)
	sec := &security{a: a, h: h, now: time.Now}
	app := fiber.New(fiber.Config{ErrorHandler: api.ErrorHandler, BodyLimit: 2 << 20, // 1 MiB uploads plus multipart framing; the files handler enforces the real caps
		// nginx on loopback sets X-Real-IP; trust it only from loopback peers so clients cannot spoof their IP.
		ProxyHeader: "X-Real-IP", TrustProxy: true, TrustProxyConfig: fiber.TrustProxyConfig{Loopback: true}})
	app.Use(requestid.New(), recover.New(), api.WithValidator(newValidator()))
	app.Use(func(c fiber.Ctx) error {
		c.Set("X-Content-Type-Options", "nosniff")
		c.Set("X-Frame-Options", "DENY")
		c.Set("Referrer-Policy", "same-origin")
		c.Set("Cache-Control", "no-store")
		return c.Next()
	})
	v1 := app.Group("/api/v1", auditLog(db, time.Now), csrfGuard)
	v1.Get("/health", func(c fiber.Ctx) error { return api.OK(c, fiber.Map{"status": "ok"}) })
	banned := ipBanGuard(a)
	v1.Post("/auth/login", banned, login(a))
	v1.Post("/auth/login/2fa", banned, login2fa(a))
	v1.Post("/auth/login/passkey/begin", banned, loginPasskeyBegin(a))
	v1.Post("/auth/login/passkey/finish", banned, loginPasskeyFinish(a))
	// Default deny: everything registered below requires a session,
	// including unknown /api/v1 paths (401 before 404).
	v1.Use(requireAuth(a))
	v1.Get("/auth/me", me)
	v1.Get("/openapi.json", openapiJSON)
	// Session-only: API tokens can never manage the login, 2FA, tokens or sessions.
	v1.Post("/auth/logout", sessionOnly, logout(a))
	v1.Post("/auth/password", sessionOnly, changePassword(a))
	v1.Post("/auth/username", sessionOnly, changeUsername(a))
	v1.Get("/auth/2fa", sessionOnly, sec.status)
	v1.Post("/auth/2fa/setup", sessionOnly, sec.setup)
	v1.Post("/auth/2fa/enable", sessionOnly, sec.enable)
	v1.Post("/auth/2fa/disable", sessionOnly, sec.disable)
	v1.Post("/auth/2fa/recovery/regenerate", sessionOnly, sec.regenerate)
	v1.Get("/auth/passkeys", sessionOnly, sec.listPasskeys)
	v1.Post("/auth/passkeys/register/begin", sessionOnly, sec.beginPasskeyRegister)
	v1.Post("/auth/passkeys/register/finish", sessionOnly, sec.finishPasskeyRegister)
	v1.Delete("/auth/passkeys/:id", sessionOnly, sec.deletePasskey)
	v1.Get("/security/audit", listAudit(db))
	v1.Get("/security/fail2ban", sec.fail2ban)
	v1.Post("/security/fail2ban/ban", sessionOnly, sec.changeFail2ban(true))
	v1.Post("/security/fail2ban/unban", sessionOnly, sec.changeFail2ban(false))
	v1.Get("/security/firewall", sec.firewall)
	v1.Get("/security/tokens", sessionOnly, sec.listTokens)
	v1.Post("/security/tokens", sessionOnly, sec.createToken)
	v1.Delete("/security/tokens/:id", sessionOnly, sec.revokeToken)
	v1.Get("/security/sessions", sessionOnly, sec.listSessions)
	v1.Delete("/security/sessions/:id", sessionOnly, sec.revokeSession)
	v1.Get("/security/bans", sessionOnly, requireAdmin, sec.listBans)
	v1.Delete("/security/bans/:ip", sessionOnly, requireAdmin, sec.unban)
	us := &users{a: a}
	v1.Get("/users", sessionOnly, requireAdmin, us.list)
	v1.Post("/users", sessionOnly, requireAdmin, us.create)
	v1.Patch("/users/:id", sessionOnly, requireAdmin, us.update)
	v1.Delete("/users/:id", sessionOnly, requireAdmin, us.remove)
	v1.Post("/users/:id/password", sessionOnly, requireAdmin, us.resetPassword)
	records := newSiteRecords(db)
	d := &dbs{registry: databaseRegistry{db: db, env: e, h: h}, sites: records}
	st := newSites(db, e, h, &d.registry, records)
	https := &httpsSetup{sites: st}
	creations := siteCreations{sites: st}
	if o.httpsWorker != nil {
		go https.run(o.httpsWorker)
		go creations.runApps(o.httpsWorker)
	}
	v1.Get("/system/env", func(c fiber.Ctx) error {
		ctx, cancel := context.WithTimeout(c.Context(), helperTimeout)
		defer cancel()
		phps, _ := st.currentPHPs(ctx)
		vers := make([]string, 0, len(phps))
		for _, p := range phps {
			vers = append(vers, p.Version)
		}
		return api.OK(c, fiber.Map{"os": e.OS, "family": e.Family, "db": e.DB, "php": vers})
	})
	releases := newReleaseCheck()
	v1.Get("/system/version", releases.show)
	v1.Post("/system/version/check", sessionOnly, releases.check)
	v1.Get("/system/rules", systemRules)
	v1.Get("/sites", st.list)
	v1.Get("/sites/importable", st.listImportable)
	v1.Post("/sites/import", st.importSites)
	v1.Post("/sites", st.create)
	v1.Get("/sites/:id", st.show)
	v1.Get("/sites/:id/https", https.status)
	v1.Post("/sites/:id/https", https.queue)
	v1.Delete("/sites/:id/https", https.disable)
	v1.Put("/sites/:id", st.update)
	v1.Put("/sites/:id/www", st.setWWW)
	v1.Delete("/sites/:id", st.remove)
	fm := &fileMgr{sites: st, h: h}
	v1.Get("/sites/:id/files", fm.list)
	v1.Delete("/sites/:id/files", fm.remove)
	v1.Get("/sites/:id/files/content", fm.read)
	v1.Put("/sites/:id/files/content", fm.write)
	v1.Post("/sites/:id/files/dir", fm.mkdir)
	v1.Post("/sites/:id/files/rename", fm.rename)
	v1.Post("/sites/:id/files/upload", fm.upload)
	cj := &cronJobs{sites: st, h: h}
	v1.Get("/sites/:id/cron", cj.list)
	v1.Post("/sites/:id/cron", cj.create)
	v1.Put("/sites/:id/cron/:cid", cj.update)
	v1.Delete("/sites/:id/cron/:cid", cj.remove)
	bh := &backupHandler{bk: o.backups}
	v1.Get("/backups/jobs", bh.listJobs)
	v1.Post("/backups/jobs", bh.createJob)
	v1.Put("/backups/jobs/:id", bh.updateJob)
	v1.Delete("/backups/jobs/:id", bh.deleteJob)
	v1.Post("/backups/jobs/:id/run", bh.runJob)
	v1.Get("/backups/runs", bh.listRuns)
	v1.Post("/backups/runs/:id/restore", bh.restore)
	v1.Delete("/backups/runs/:id", bh.deleteRun)
	v1.Get("/backup-targets", bh.listTargets)
	v1.Post("/backup-targets", bh.createTarget)
	v1.Post("/backup-targets/test", bh.testTarget)
	v1.Put("/backup-targets/:id", bh.updateTarget)
	v1.Delete("/backup-targets/:id", bh.deleteTarget)
	ng := &nginxCfg{h: h, snip: &snippetState{sites: st, h: h}}
	v1.Get("/nginx/files", ng.listFiles)
	v1.Get("/nginx/files/content", ng.readFile)
	v1.Post("/nginx/files/test", ng.testFile)
	v1.Put("/nginx/files/content", ng.saveFile)
	v1.Get("/nginx/snippets", ng.catalogue)
	v1.Post("/nginx/snippets/preview", ng.previewAny)
	v1.Get("/sites/:id/snippets", ng.siteList)
	v1.Post("/sites/:id/snippets/:name/preview", ng.sitePreview)
	v1.Put("/sites/:id/snippets/:name", ng.enable)
	v1.Delete("/sites/:id/snippets/:name", ng.disable)
	v1.Post("/sites/:id/vhost/reset", ng.resetVhost)
	v1.Get("/php", st.phpInfo)
	v1.Get("/php/legacy", st.phpLegacy)
	v1.Post("/php/install", sessionOnly, st.installPHP)
	v1.Delete("/php/:version", sessionOnly, st.removePHP)
	v1.Post("/php/:version/default", sessionOnly, st.setDefaultPHP)
	v1.Put("/php/:version/ini", st.putIni)
	v1.Get("/system/timezone", getTimezone(h))
	v1.Put("/system/timezone", sessionOnly, requireAdmin, setTimezone(h))
	v1.Get("/system/packages", packageStatus(h, false, false))
	v1.Post("/system/packages/check", packageStatus(h, false, true))
	v1.Get("/system/packages/system", packageStatus(h, true, false))
	v1.Post("/system/packages/system/check", packageStatus(h, true, true))
	v1.Post("/system/packages/upgrade", sessionOnly, upgradePackages(h))
	v1.Get("/php/:version/packages", st.phpPackages)
	v1.Post("/php/:version/packages", st.addPHPPackage)
	v1.Delete("/php/:version/packages/:package", st.removePHPPackage)
	v1.Get("/php/:version/extensions", st.listExt)
	v1.Post("/php/:version/extensions", st.addExt)
	v1.Delete("/php/:version/extensions/:ext", st.deleteExt)
	v1.Get("/db-server", d.info)
	v1.Get("/db-server/live", d.live)
	v1.Post("/db-server/sync", d.syncRegistry)
	v1.Post("/db-server/adopt", d.adopt)
	v1.Get("/databases", d.listDBs)
	v1.Post("/databases", d.createDB)
	v1.Get("/databases/:id", d.showDB)
	v1.Delete("/databases/:id", d.removeDB)
	v1.Get("/db-users", d.listUsers)
	v1.Post("/db-users", d.createUser)
	v1.Get("/db-users/:id", d.showUser)
	v1.Post("/db-users/:id/password", d.setPassword)
	v1.Put("/db-users/:id/grants", d.putGrants)
	v1.Delete("/db-users/:id", d.removeUser)
	ce := &certs{h: h, now: time.Now}
	v1.Get("/certificates", ce.list)
	v1.Post("/certificates", ce.issue)
	v1.Post("/certificates/upload", ce.upload)
	v1.Post("/certificates/:domain/renew", ce.renew)
	v1.Delete("/certificates/:domain", ce.remove)
	v1.Get("/search", search(db, records))
	v1.Get("/system/metrics", metrics(sysinfo.New(isolation.Home(""))))
	sv := &services{env: e, h: h}
	v1.Get("/services", sv.list)
	v1.Post("/services/:unit/test", sv.testConfig)
	v1.Post("/services/:unit/:action", sv.act)
	lg := newLogs(h, shuttingDown(app))
	v1.Get("/logs", lg.list)
	v1.Get("/logs/:id", lg.tail)
	v1.Get("/logs/:id/stream", lg.stream)
	tl := &tools{env: e, h: h, https: https.requests(), creations: creations}
	v1.Get("/tools", sessionOnly, tl.list)
	v1.Post("/tools/:tool/run", sessionOnly, tl.run)
	v1.Get("/tools/jobs", sessionOnly, tl.jobs)
	v1.Get("/tools/jobs/:id", sessionOnly, tl.job)
	v1.Get("/tools/jobs/:id/https", sessionOnly, tl.jobHTTPS)
	v1.Get("/tools/jobs/:id/site", sessionOnly, tl.jobSite)
	mh := &monitorHandler{mon: o.monitor}
	v1.Get("/monitoring/status", mh.status)
	v1.Get("/monitoring/settings", mh.getSettings)
	v1.Put("/monitoring/settings", mh.putSettings)
	nh := &notifyHandler{ntf: o.notifier}
	v1.Get("/monitoring/channels", nh.listChannels)
	v1.Post("/monitoring/channels", sessionOnly, nh.createChannel)
	v1.Put("/monitoring/channels/:id", sessionOnly, nh.updateChannel)
	v1.Delete("/monitoring/channels/:id", sessionOnly, nh.deleteChannel)
	v1.Post("/monitoring/channels/:id/test", sessionOnly, nh.testChannel)
	build, _ := fs.Sub(web.Build, "build")
	app.Use(spa(build))
	return app
}
