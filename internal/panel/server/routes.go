package server

import (
	"fmt"
	"strings"

	"github.com/gofiber/fiber/v3"

	"meow/internal/panel/auth"
)

// access is a route's access class: who may call it, beyond the rules every
// authenticated request follows (a "read" API token may only GET and HEAD;
// a role that cannot write may only GET and HEAD). The zero value, authed,
// is the default: a session or any API token, writers only for a change,
// refused while the user must change the password.
type access uint8

const (
	authed access = 0
	// public routes are served without a session. They are registered
	// before requireAuth.
	public access = 1 << iota
	// banGuard refuses a client IP banned for failed logins before the
	// handler reads any credential (ipBanGuard).
	banGuard
	// session refuses API tokens (sessionOnly): passwords, 2FA, tokens,
	// sessions and other routes that need a logged-in browser.
	session
	// admin lets only admins through (requireAdmin). It is always combined
	// with session.
	admin
	// viewerWrite lets a role that cannot write still use this
	// state-changing route: leaving, and managing its own account.
	viewerWrite
	// duringPasswordChange keeps the route open to a user who must change
	// the password first.
	duringPasswordChange

	// loginStep is a login route: public, behind the IP ban.
	loginStep = public | banGuard
)

// String names the class's flags, for test failures and panics.
func (a access) String() string {
	if a == authed {
		return "authed"
	}
	var names []string
	for _, f := range []struct {
		bit  access
		name string
	}{{public, "public"}, {banGuard, "banGuard"}, {session, "session"}, {admin, "admin"},
		{viewerWrite, "viewerWrite"}, {duringPasswordChange, "duringPasswordChange"}} {
		if a&f.bit != 0 {
			names = append(names, f.name)
		}
	}
	return strings.Join(names, "|")
}

// route is what the panel declares about one route: its access class and,
// when the label generated from the pattern would read badly, its audit
// action label (actionLabel).
type route struct {
	access access
	audit  string
}

// routeTable declares every /api/v1 route, keyed "METHOD /api/v1/pattern".
// It is the one place a route's access class is declared
// (docs/adr/0002-roles.md): the router adds sessionOnly, requireAdmin and
// ipBanGuard from it, and requireAuth reads viewerWrite and
// duringPasswordChange from it. Registering a route that is not listed, or
// listing one that is not registered, panics in New.
var routeTable = map[string]route{
	"GET /api/v1/health":                            {public, ""},
	"POST /api/v1/auth/login":                       {loginStep, "auth.login"},
	"POST /api/v1/auth/login/2fa":                   {loginStep, "auth.login.2fa"},
	"POST /api/v1/auth/login/passkey/begin":         {loginStep, "auth.login.passkey.begin"},
	"POST /api/v1/auth/login/passkey/finish":        {loginStep, "auth.login.passkey.finish"},
	"GET /api/v1/auth/me":                           {duringPasswordChange, ""},
	"GET /api/v1/openapi.json":                      {authed, ""},
	"POST /api/v1/auth/logout":                      {session | viewerWrite | duringPasswordChange, "auth.logout"},
	"POST /api/v1/auth/password":                    {session | viewerWrite | duringPasswordChange, "auth.password.change"},
	"POST /api/v1/auth/username":                    {session, "auth.username.change"},
	"GET /api/v1/auth/2fa":                          {session, ""},
	"POST /api/v1/auth/2fa/setup":                   {session, "auth.2fa.setup"},
	"POST /api/v1/auth/2fa/enable":                  {session, "auth.2fa.enable"},
	"POST /api/v1/auth/2fa/disable":                 {session, "auth.2fa.disable"},
	"POST /api/v1/auth/2fa/recovery/regenerate":     {session, "auth.2fa.recovery.regenerate"},
	"GET /api/v1/auth/passkeys":                     {session, ""},
	"POST /api/v1/auth/passkeys/register/begin":     {session, "auth.passkeys.register.begin"},
	"POST /api/v1/auth/passkeys/register/finish":    {session, "auth.passkeys.register.finish"},
	"DELETE /api/v1/auth/passkeys/:id":              {session, "auth.passkeys.delete"},
	"GET /api/v1/security/audit":                    {authed, ""},
	"GET /api/v1/security/fail2ban":                 {authed, ""},
	"POST /api/v1/security/fail2ban/ban":            {session, "security.fail2ban.ban"},
	"POST /api/v1/security/fail2ban/unban":          {session, "security.fail2ban.unban"},
	"GET /api/v1/security/firewall":                 {authed, ""},
	"GET /api/v1/security/tokens":                   {session, ""},
	"POST /api/v1/security/tokens":                  {session, "security.token.create"},
	"DELETE /api/v1/security/tokens/:id":            {session, "security.token.revoke"},
	"GET /api/v1/security/sessions":                 {session, ""},
	"DELETE /api/v1/security/sessions/:id":          {session, "security.session.revoke"},
	"GET /api/v1/security/bans":                     {session | admin, ""},
	"DELETE /api/v1/security/bans/:ip":              {session | admin, "security.ban.remove"},
	"GET /api/v1/users":                             {session | admin, ""},
	"POST /api/v1/users":                            {session | admin, "users.create"},
	"PATCH /api/v1/users/:id":                       {session | admin, "users.update"},
	"DELETE /api/v1/users/:id":                      {session | admin, "users.delete"},
	"POST /api/v1/users/:id/password":               {session | admin, "users.password.reset"},
	"GET /api/v1/system/env":                        {authed, ""},
	"GET /api/v1/system/version":                    {duringPasswordChange, ""},
	"POST /api/v1/system/version/check":             {session | duringPasswordChange, ""},
	"GET /api/v1/system/rules":                      {duringPasswordChange, ""},
	"GET /api/v1/sites":                             {authed, ""},
	"GET /api/v1/sites/importable":                  {authed, ""},
	"POST /api/v1/sites/import":                     {authed, ""},
	"POST /api/v1/sites":                            {authed, ""},
	"GET /api/v1/sites/:id":                         {authed, ""},
	"GET /api/v1/sites/:id/https":                   {authed, ""},
	"POST /api/v1/sites/:id/https":                  {authed, ""},
	"DELETE /api/v1/sites/:id/https":                {authed, ""},
	"PUT /api/v1/sites/:id":                         {authed, ""},
	"PUT /api/v1/sites/:id/www":                     {authed, ""},
	"DELETE /api/v1/sites/:id":                      {authed, ""},
	"GET /api/v1/sites/:id/files":                   {authed, ""},
	"DELETE /api/v1/sites/:id/files":                {authed, ""},
	"GET /api/v1/sites/:id/files/content":           {authed, ""},
	"PUT /api/v1/sites/:id/files/content":           {authed, ""},
	"POST /api/v1/sites/:id/files/dir":              {authed, ""},
	"POST /api/v1/sites/:id/files/rename":           {authed, ""},
	"POST /api/v1/sites/:id/files/upload":           {authed, ""},
	"GET /api/v1/sites/:id/cron":                    {authed, ""},
	"POST /api/v1/sites/:id/cron":                   {authed, ""},
	"PUT /api/v1/sites/:id/cron/:cid":               {authed, ""},
	"DELETE /api/v1/sites/:id/cron/:cid":            {authed, ""},
	"GET /api/v1/backups/jobs":                      {authed, ""},
	"POST /api/v1/backups/jobs":                     {authed, ""},
	"PUT /api/v1/backups/jobs/:id":                  {authed, ""},
	"DELETE /api/v1/backups/jobs/:id":               {authed, ""},
	"POST /api/v1/backups/jobs/:id/run":             {authed, ""},
	"GET /api/v1/backups/runs":                      {authed, ""},
	"POST /api/v1/backups/runs/:id/restore":         {authed, ""},
	"DELETE /api/v1/backups/runs/:id":               {authed, ""},
	"GET /api/v1/backup-targets":                    {authed, ""},
	"POST /api/v1/backup-targets":                   {authed, ""},
	"POST /api/v1/backup-targets/test":              {authed, ""},
	"PUT /api/v1/backup-targets/:id":                {authed, ""},
	"DELETE /api/v1/backup-targets/:id":             {authed, ""},
	"GET /api/v1/nginx/files":                       {authed, ""},
	"GET /api/v1/nginx/files/content":               {authed, ""},
	"POST /api/v1/nginx/files/test":                 {authed, ""},
	"PUT /api/v1/nginx/files/content":               {authed, ""},
	"GET /api/v1/nginx/snippets":                    {authed, ""},
	"POST /api/v1/nginx/snippets/preview":           {authed, ""},
	"GET /api/v1/sites/:id/snippets":                {authed, ""},
	"POST /api/v1/sites/:id/snippets/:name/preview": {authed, ""},
	"PUT /api/v1/sites/:id/snippets/:name":          {authed, ""},
	"DELETE /api/v1/sites/:id/snippets/:name":       {authed, ""},
	"POST /api/v1/sites/:id/vhost/reset":            {authed, ""},
	"GET /api/v1/php":                               {authed, ""},
	"GET /api/v1/php/legacy":                        {authed, ""},
	"POST /api/v1/php/install":                      {session, ""},
	"DELETE /api/v1/php/:version":                   {session, ""},
	"POST /api/v1/php/:version/default":             {session, ""},
	"PUT /api/v1/php/:version/ini":                  {authed, ""},
	"GET /api/v1/system/timezone":                   {authed, ""},
	"PUT /api/v1/system/timezone":                   {session | admin, ""},
	"GET /api/v1/system/packages":                   {authed, ""},
	"POST /api/v1/system/packages/check":            {authed, ""},
	"GET /api/v1/system/packages/system":            {authed, ""},
	"POST /api/v1/system/packages/system/check":     {authed, ""},
	"POST /api/v1/system/packages/upgrade":          {session, ""},
	"GET /api/v1/php/:version/packages":             {authed, ""},
	"POST /api/v1/php/:version/packages":            {authed, ""},
	"DELETE /api/v1/php/:version/packages/:package": {authed, ""},
	"GET /api/v1/php/:version/extensions":           {authed, ""},
	"POST /api/v1/php/:version/extensions":          {authed, ""},
	"DELETE /api/v1/php/:version/extensions/:ext":   {authed, ""},
	"GET /api/v1/db-server":                         {authed, ""},
	"GET /api/v1/db-server/live":                    {authed, ""},
	"POST /api/v1/db-server/sync":                   {authed, ""},
	"POST /api/v1/db-server/adopt":                  {authed, ""},
	"GET /api/v1/databases":                         {authed, ""},
	"POST /api/v1/databases":                        {authed, ""},
	"GET /api/v1/databases/:id":                     {authed, ""},
	"DELETE /api/v1/databases/:id":                  {authed, ""},
	"GET /api/v1/db-users":                          {authed, ""},
	"POST /api/v1/db-users":                         {authed, ""},
	"GET /api/v1/db-users/:id":                      {authed, ""},
	"POST /api/v1/db-users/:id/password":            {authed, ""},
	"PUT /api/v1/db-users/:id/grants":               {authed, ""},
	"DELETE /api/v1/db-users/:id":                   {authed, ""},
	"GET /api/v1/certificates":                      {authed, ""},
	"POST /api/v1/certificates":                     {authed, ""},
	"POST /api/v1/certificates/upload":              {authed, ""},
	"POST /api/v1/certificates/:domain/renew":       {authed, ""},
	"DELETE /api/v1/certificates/:domain":           {authed, ""},
	"GET /api/v1/search":                            {authed, ""},
	"GET /api/v1/system/metrics":                    {authed, ""},
	"GET /api/v1/services":                          {authed, ""},
	"POST /api/v1/services/:unit/test":              {authed, ""},
	"POST /api/v1/services/:unit/:action":           {authed, "services.control"},
	"GET /api/v1/logs":                              {authed, ""},
	"GET /api/v1/logs/:id":                          {authed, ""},
	"GET /api/v1/logs/:id/stream":                   {authed, ""},
	"GET /api/v1/tools":                             {session, ""},
	"POST /api/v1/tools/:tool/run":                  {session, ""},
	"GET /api/v1/tools/jobs":                        {session, ""},
	"GET /api/v1/tools/jobs/:id":                    {session, ""},
	"GET /api/v1/tools/jobs/:id/https":              {session, ""},
	"GET /api/v1/tools/jobs/:id/site":               {session, ""},
	"GET /api/v1/monitoring/status":                 {authed, ""},
	"GET /api/v1/monitoring/settings":               {authed, ""},
	"PUT /api/v1/monitoring/settings":               {authed, ""},
	"GET /api/v1/monitoring/channels":               {authed, ""},
	"POST /api/v1/monitoring/channels":              {session, ""},
	"PUT /api/v1/monitoring/channels/:id":           {session, ""},
	"DELETE /api/v1/monitoring/channels/:id":        {session, ""},
	"POST /api/v1/monitoring/channels/:id/test":     {session, ""},
}

// router registers the /api/v1 routes, each with the guards its routeTable
// entry declares.
type router struct {
	g        fiber.Router
	prefix   string
	banGuard fiber.Handler
	authed   bool // requireAuth is installed: only non-public routes from here on
	added    map[string]bool
}

func newRouter(g fiber.Router, prefix string, a *auth.Service) *router {
	return &router{g: g, prefix: prefix, banGuard: ipBanGuard(a), added: map[string]bool{}}
}

// requireAuth installs the session check: every route registered after it,
// and every unknown path below the prefix, needs a session (401 before 404).
func (r *router) requireAuth(a *auth.Service) {
	r.g.Use(requireAuth(a))
	r.authed = true
}

func (r *router) get(path string, h fiber.Handler)    { r.add(fiber.MethodGet, path, h) }
func (r *router) post(path string, h fiber.Handler)   { r.add(fiber.MethodPost, path, h) }
func (r *router) put(path string, h fiber.Handler)    { r.add(fiber.MethodPut, path, h) }
func (r *router) patch(path string, h fiber.Handler)  { r.add(fiber.MethodPatch, path, h) }
func (r *router) delete(path string, h fiber.Handler) { r.add(fiber.MethodDelete, path, h) }

// add registers h behind the guards of the route's declared access class.
func (r *router) add(method, path string, h fiber.Handler) {
	key := method + " " + r.prefix + path
	rt, ok := routeTable[key]
	if !ok {
		panic(fmt.Sprintf("server: route %s has no routeTable entry", key))
	}
	if err := rt.access.check(path, r.authed); err != nil {
		panic(fmt.Sprintf("server: route %s: %v", key, err))
	}
	r.added[key] = true
	var chain []any
	if rt.access&banGuard != 0 {
		chain = append(chain, r.banGuard)
	}
	if rt.access&session != 0 {
		chain = append(chain, sessionOnly)
	}
	if rt.access&admin != 0 {
		chain = append(chain, requireAdmin)
	}
	chain = append(chain, h)
	r.g.Add([]string{method}, path, chain[0], chain[1:]...)
}

// check refuses class combinations the guards cannot enforce.
func (a access) check(path string, authed bool) error {
	switch {
	case a&public != 0 && a != public && a != loginStep:
		return fmt.Errorf("a public route takes no session guard")
	case a&public != 0 && authed:
		return fmt.Errorf("public route registered after requireAuth")
	case a&public == 0 && !authed:
		return fmt.Errorf("route registered before requireAuth")
	case a&admin != 0 && a&session == 0:
		return fmt.Errorf("admin routes are session-only")
	case a&(viewerWrite|duringPasswordChange) != 0 && strings.Contains(path, ":"):
		// requireAuth runs before routing and matches these by literal path.
		return fmt.Errorf("viewerWrite and duringPasswordChange need a path without parameters")
	}
	return nil
}

// done panics if a routeTable entry was never registered.
func (r *router) done() {
	for key := range routeTable {
		if !r.added[key] {
			panic(fmt.Sprintf("server: routeTable lists %s, which is not registered", key))
		}
	}
}

// accessOf is the declared class of the request's method and literal path
// (authed when the path is not a declared route).
func accessOf(c fiber.Ctx) access {
	return routeTable[c.Method()+" "+c.Path()].access
}
