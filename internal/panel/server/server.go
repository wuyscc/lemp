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
	"meow/internal/panel/databases"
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
	sec := &security{a: a, now: time.Now}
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
	// Each route's guards come from its access class in routeTable (routes.go).
	rt := newRouter(v1, "/api/v1", a)
	rt.get("/health", func(c fiber.Ctx) error { return api.OK(c, fiber.Map{"status": "ok"}) })
	rt.post("/auth/login", login(a))
	rt.post("/auth/login/2fa", login2fa(a))
	rt.post("/auth/login/passkey/begin", loginPasskeyBegin(a))
	rt.post("/auth/login/passkey/finish", loginPasskeyFinish(a))
	// Default deny: everything registered below requires a session,
	// including unknown /api/v1 paths (401 before 404).
	rt.requireAuth(a)
	rt.get("/auth/me", me)
	rt.get("/openapi.json", openapiJSON)
	rt.post("/auth/logout", logout(a))
	rt.post("/auth/password", changePassword(a))
	rt.post("/auth/username", changeUsername(a))
	rt.get("/auth/2fa", sec.status)
	rt.post("/auth/2fa/setup", sec.setup)
	rt.post("/auth/2fa/enable", sec.enable)
	rt.post("/auth/2fa/disable", sec.disable)
	rt.post("/auth/2fa/recovery/regenerate", sec.regenerate)
	rt.get("/auth/passkeys", sec.listPasskeys)
	rt.post("/auth/passkeys/register/begin", sec.beginPasskeyRegister)
	rt.post("/auth/passkeys/register/finish", sec.finishPasskeyRegister)
	rt.delete("/auth/passkeys/:id", sec.deletePasskey)
	rt.get("/security/audit", listAudit(db))
	hostSec := &hostSecurity{h: h}
	rt.get("/security/fail2ban", hostSec.fail2ban)
	rt.post("/security/fail2ban/ban", hostSec.changeFail2ban(true))
	rt.post("/security/fail2ban/unban", hostSec.changeFail2ban(false))
	rt.get("/security/firewall", hostSec.firewall)
	rt.get("/security/ssh", readHostSecurity(h.SecuritySSH))
	rt.put("/security/ssh", updateHostSecurity(h.StageSSH))
	rt.get("/security/nftables", readHostSecurity(h.SecurityNFT))
	rt.put("/security/nftables", updateHostSecurity(h.StageNFT))
	rt.post("/security/change/finish", hostSecurityAction(h.FinishSecurity))
	rt.get("/security/probes", readHostSecurity(h.SecurityProbes))
	rt.put("/security/probes", updateHostSecurity(h.SetSecurityProbes))
	rt.get("/security/probes/findings", hostSec.probeFindings)
	rt.put("/security/probes/monitor", updateHostSecurity(h.ConfigureProbeMonitor))
	rt.post("/security/probes/action", updateHostSecurity(h.HandleProbeFinding))
	rt.get("/security/clamav", readHostSecurity(h.ClamAV))
	rt.put("/security/clamav", updateHostSecurity(h.ConfigureClamAV))
	rt.post("/security/clamav/install", runHostSecurity(h.InstallClamAV))
	rt.post("/security/clamav/update", runHostSecurity(h.StartClamAVUpdate))
	rt.post("/security/clamav/scan", updateHostSecurity(h.StartClamAVScan))
	rt.get("/security/clamav/jobs/:id", readConsoleJob(h.ClamAVJob))
	rt.get("/security/clamav/reports/:id", readClamAVReport(h))
	rt.get("/security/tokens", sec.listTokens)
	rt.post("/security/tokens", sec.createToken)
	rt.delete("/security/tokens/:id", sec.revokeToken)
	rt.get("/security/sessions", sec.listSessions)
	rt.delete("/security/sessions/:id", sec.revokeSession)
	rt.get("/security/bans", sec.listBans)
	rt.delete("/security/bans/:ip", sec.unban)
	us := &users{a: a}
	rt.get("/users", us.list)
	rt.post("/users", us.create)
	rt.patch("/users/:id", us.update)
	rt.delete("/users/:id", us.remove)
	rt.post("/users/:id/password", us.resetPassword)
	records := newSiteRecords(db)
	phpRT := newPHPRuntime(db, e, h)
	sched := newSiteSchedules(records, db, h, phpRT)
	reg := databases.NewRegistry(db, e, h)
	d := &dbs{registry: reg, sites: records}
	st := newSites(db, e, h, reg, records, phpRT, sched)
	https := &httpsSetup{sites: st}
	creations := siteCreations{sites: st}
	if o.httpsWorker != nil {
		go https.run(o.httpsWorker)
		go creations.runApps(o.httpsWorker)
	}
	rt.get("/system/env", func(c fiber.Ctx) error {
		ctx, cancel := context.WithTimeout(c.Context(), helperTimeout)
		defer cancel()
		return api.OK(c, fiber.Map{"os": e.OS, "family": e.Family, "db": e.DB, "php": phpRT.versions(ctx)})
	})
	releases := newReleaseCheck(h)
	rt.get("/system/version", releases.show)
	rt.post("/system/version/check", releases.check)
	rt.get("/system/version/notes", releases.notes)
	rt.post("/system/version/update", releases.startUpdate)
	rt.get("/system/version/update/:id", releases.updateStatus)
	rt.get("/system/rules", systemRules)
	rt.get("/sites", st.list)
	rt.get("/sites/importable", st.listImportable)
	rt.post("/sites/import", st.importSites)
	rt.post("/sites", st.create)
	rt.get("/sites/:id", st.show)
	rt.get("/sites/:id/https", https.status)
	rt.post("/sites/:id/https", https.queue)
	rt.delete("/sites/:id/https", https.disable)
	rt.put("/sites/:id", st.update)
	rt.put("/sites/:id/www", st.setWWW)
	rt.delete("/sites/:id", st.remove)
	fm := &fileMgr{records: records, h: h}
	rt.get("/sites/:id/files", fm.list)
	rt.delete("/sites/:id/files", fm.remove)
	rt.get("/sites/:id/files/content", fm.read)
	rt.put("/sites/:id/files/content", fm.write)
	rt.post("/sites/:id/files/dir", fm.mkdir)
	rt.post("/sites/:id/files/rename", fm.rename)
	rt.post("/sites/:id/files/upload", fm.upload)
	cj := &cronHandler{schedules: sched}
	rt.get("/sites/:id/cron", cj.list)
	rt.post("/sites/:id/cron", cj.create)
	rt.put("/sites/:id/cron/:cid", cj.update)
	rt.delete("/sites/:id/cron/:cid", cj.remove)
	bh := &backupHandler{bk: o.backups}
	rt.get("/backups/jobs", bh.listJobs)
	rt.post("/backups/jobs", bh.createJob)
	rt.put("/backups/jobs/:id", bh.updateJob)
	rt.delete("/backups/jobs/:id", bh.deleteJob)
	rt.post("/backups/jobs/:id/run", bh.runJob)
	rt.get("/backups/runs", bh.listRuns)
	rt.post("/backups/runs/:id/restore", bh.restore)
	rt.delete("/backups/runs/:id", bh.deleteRun)
	rt.get("/backup-targets", bh.listTargets)
	rt.post("/backup-targets", bh.createTarget)
	rt.post("/backup-targets/test", bh.testTarget)
	rt.put("/backup-targets/:id", bh.updateTarget)
	rt.delete("/backup-targets/:id", bh.deleteTarget)
	ng := &nginxCfg{h: h, records: records}
	rt.get("/nginx/files", ng.listFiles)
	rt.get("/nginx/files/content", ng.readFile)
	rt.post("/nginx/files/test", ng.testFile)
	rt.put("/nginx/files/content", ng.saveFile)
	rt.get("/nginx/snippets", ng.catalogue)
	rt.post("/nginx/snippets/preview", ng.previewAny)
	rt.get("/sites/:id/snippets", st.listSnippets)
	rt.post("/sites/:id/snippets/:name/preview", st.previewSnippet)
	rt.put("/sites/:id/snippets/:name", st.enableSnippet)
	rt.delete("/sites/:id/snippets/:name", st.disableSnippet)
	rt.post("/sites/:id/vhost/reset", st.resetVhost)
	rt.get("/php", phpRT.info)
	rt.get("/php/legacy", phpRT.legacy)
	rt.post("/php/install", phpRT.install)
	rt.delete("/php/:version", phpRT.remove)
	rt.post("/php/:version/default", phpRT.setDefault)
	rt.put("/php/:version/ini", phpRT.putIni)
	rt.get("/system/timezone", getTimezone(h))
	rt.put("/system/timezone", setTimezone(h))
	ce := &certs{h: h, now: time.Now}
	rt.get("/system/acme-email", ce.getACMEEmail)
	rt.put("/system/acme-email", ce.setACMEEmail)
	rt.get("/system/packages", packageStatus(h, false, false))
	rt.post("/system/packages/check", packageStatus(h, false, true))
	rt.get("/system/packages/system", packageStatus(h, true, false))
	rt.post("/system/packages/system/check", packageStatus(h, true, true))
	rt.post("/system/packages/upgrade", upgradePackages(h))
	rt.get("/php/:version/packages", phpRT.packages)
	rt.post("/php/:version/packages", phpRT.addPackage)
	rt.delete("/php/:version/packages/:package", phpRT.removePackage)
	rt.get("/php/:version/extensions", phpRT.listExt)
	rt.post("/php/:version/extensions", phpRT.addExt)
	rt.delete("/php/:version/extensions/:ext", phpRT.deleteExt)
	rt.get("/db-server", d.info)
	rt.get("/db-server/live", d.live)
	rt.post("/db-server/sync", d.syncRegistry)
	rt.post("/db-server/adopt", d.adopt)
	rt.put("/db-server/remote-access", d.setRemoteAccess)
	rt.get("/db-server/logging", d.logging)
	rt.put("/db-server/logging", d.setLogging)
	rt.get("/databases", d.listDBs)
	rt.post("/databases", d.createDB)
	rt.get("/databases/:id", d.showDB)
	rt.delete("/databases/:id", d.removeDB)
	rt.get("/db-users", d.listUsers)
	rt.post("/db-users", d.createUser)
	rt.get("/db-users/:id", d.showUser)
	rt.post("/db-users/:id/password", d.setPassword)
	rt.put("/db-users/:id/grants", d.putGrants)
	rt.delete("/db-users/:id", d.removeUser)
	rt.get("/certificates", ce.list)
	rt.post("/certificates", ce.issue)
	rt.post("/certificates/upload", ce.upload)
	rt.post("/certificates/:domain/renew", ce.renew)
	rt.delete("/certificates/:domain", ce.remove)
	rt.get("/search", search(db, records))
	rt.get("/system/metrics", metrics(sysinfo.New(isolation.Home(""))))
	sv := &services{h: h}
	rt.get("/services", sv.list)
	rt.post("/services/:unit/test", sv.testConfig)
	rt.post("/services/:unit/:action", sv.act)
	lg := newLogs(h, shuttingDown(app))
	rt.get("/logs", lg.list)
	rt.get("/logs/:id", lg.tail)
	rt.get("/logs/:id/stream", lg.stream)
	tl := &tools{env: e, h: h, php: phpRT, https: https.requests(), creations: creations}
	rt.get("/tools", tl.list)
	rt.post("/tools/:tool/run", tl.run)
	rt.get("/tools/jobs", tl.jobs)
	rt.get("/tools/jobs/:id", readConsoleJob(h.ToolsStatus))
	rt.get("/tools/jobs/:id/https", tl.jobHTTPS)
	rt.get("/tools/jobs/:id/site", tl.jobSite)
	mh := &monitorHandler{mon: o.monitor}
	rt.get("/monitoring/status", mh.status)
	rt.get("/monitoring/settings", mh.getSettings)
	rt.put("/monitoring/settings", mh.putSettings)
	nh := &notifyHandler{ntf: o.notifier}
	rt.get("/monitoring/channels", nh.listChannels)
	rt.post("/monitoring/channels", nh.createChannel)
	rt.put("/monitoring/channels/:id", nh.updateChannel)
	rt.delete("/monitoring/channels/:id", nh.deleteChannel)
	rt.post("/monitoring/channels/:id/test", nh.testChannel)
	rt.done()
	build, _ := fs.Sub(web.Build, "build")
	app.Use(spa(build))
	return app
}
