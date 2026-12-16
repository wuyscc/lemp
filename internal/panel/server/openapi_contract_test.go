package server

import (
	"encoding"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"

	"meow/internal/core/hostsecurity"
	"meow/internal/core/packages"
	"meow/internal/core/stack/db"
	"meow/internal/core/update"
	"meow/internal/panel/auth"
	"meow/internal/panel/backups"
	"meow/internal/panel/databases"
	"meow/internal/panel/helper/rpc"
	"meow/internal/panel/monitoring"
	"meow/internal/panel/sysinfo"
)

// contract names the Go types behind one openapi.json operation: req is
// what the handler binds the JSON (or form) body into, resp is the "data" of
// the 2xx envelope it answers with. nil means the operation has no such
// body; an untyped value means it has one that no named Go type describes
// (a fiber.Map, an inline struct, or a raw document), so the test only
// checks that the spec describes a body there too.
type contract struct{ req, resp any }

// untyped is a body the handler builds without a named Go type; the string
// says what it is.
type untyped string

// apiContracts lists every operation in openapi.json, keyed as the spec
// writes it. TestOpenAPIMatchesGoTypes fails on an operation without a row
// and on a row without an operation, so a new endpoint must say here which
// Go types carry its bodies.
var apiContracts = map[string]contract{
	"GET /auth/2fa":                       {nil, auth.TOTPStatus{}},
	"POST /auth/2fa/disable":              {disable2faReq{}, untyped("empty fiber.Map")},
	"POST /auth/2fa/enable":               {codeReq{}, untyped("fiber.Map{recovery_codes}")},
	"POST /auth/2fa/recovery/regenerate":  {codeReq{}, untyped("fiber.Map{recovery_codes}")},
	"POST /auth/2fa/setup":                {nil, untyped("fiber.Map{secret, uri}")},
	"POST /auth/login":                    {loginReq{}, untyped("auth.User or the fiber.Map MFA challenge (LoginResult oneOf); the User branch is checked by GET /auth/me")},
	"POST /auth/login/2fa":                {login2faReq{}, auth.User{}},
	"POST /auth/login/passkey/begin":      {passkeyLoginBeginReq{}, untyped("fiber.Map{options, challenge_token}")},
	"POST /auth/login/passkey/finish":     {passkeyLoginFinishReq{}, auth.User{}},
	"POST /auth/logout":                   {nil, untyped("empty fiber.Map")},
	"GET /auth/me":                        {nil, auth.User{}},
	"GET /auth/passkeys":                  {nil, []auth.PasskeyInfo{}},
	"POST /auth/passkeys/register/begin":  {nil, untyped("fiber.Map{options, challenge_token}")},
	"POST /auth/passkeys/register/finish": {passkeyRegisterFinishReq{}, auth.PasskeyInfo{}},
	"DELETE /auth/passkeys/{id}":          {nil, untyped("empty fiber.Map")},
	"POST /auth/password":                 {passwordReq{}, untyped("empty fiber.Map")},
	"POST /auth/username":                 {usernameReq{}, untyped("fiber.Map{username}")},

	"GET /backup-targets":             {nil, []backups.BackupTarget{}},
	"POST /backup-targets":            {backups.TargetInput{}, backups.BackupTarget{}},
	"POST /backup-targets/test":       {backups.TargetTestInput{}, backups.TargetTest{}},
	"PUT /backup-targets/{id}":        {backups.TargetInput{}, backups.BackupTarget{}},
	"DELETE /backup-targets/{id}":     {nil, untyped("empty fiber.Map")},
	"GET /backups/jobs":               {nil, []backups.BackupJob{}},
	"POST /backups/jobs":              {backups.JobInput{}, backups.BackupJob{}},
	"PUT /backups/jobs/{id}":          {backups.JobInput{}, backups.BackupJob{}},
	"DELETE /backups/jobs/{id}":       {nil, untyped("empty fiber.Map")},
	"POST /backups/jobs/{id}/run":     {nil, backups.BackupRun{}},
	"GET /backups/runs":               {nil, []backups.BackupRun{}},
	"DELETE /backups/runs/{id}":       {nil, untyped("empty fiber.Map")},
	"POST /backups/runs/{id}/restore": {backups.RestoreInput{}, backups.BackupRun{}},

	"GET /certificates":                 {nil, []Cert{}},
	"POST /certificates":                {issueReq{}, issuedCert{}},
	"POST /certificates/upload":         {uploadReq{}, Cert{}},
	"DELETE /certificates/{domain}":     {nil, untyped("empty fiber.Map")},
	"POST /certificates/{domain}/renew": {nil, Cert{}},

	"GET /databases":               {nil, []databases.Database{}},
	"POST /databases":              {databases.CreateDBRequest{}, databases.Database{}},
	"GET /databases/{id}":          {nil, databases.Database{}},
	"DELETE /databases/{id}":       {nil, untyped("empty fiber.Map")},
	"GET /db-server":               {nil, dbServerInfo{}},
	"POST /db-server/adopt":        {databases.AdoptRequest{}, untyped("a Database or a DBUser")},
	"GET /db-server/live":          {nil, databases.LiveServer{}},
	"PUT /db-server/remote-access": {remoteAccessReq{}, remoteAccess{}},
	"GET /db-server/logging":       {nil, db.Logging{}},
	"PUT /db-server/logging":       {db.LoggingUpdate{}, db.Logging{}},
	"POST /db-server/sync":         {nil, databases.LiveServer{}},
	"GET /db-users":                {nil, []databases.DBUser{}},
	"POST /db-users":               {databases.CreateUserRequest{}, databases.DBUser{}},
	"GET /db-users/{id}":           {nil, databases.DBUser{}},
	"DELETE /db-users/{id}":        {nil, untyped("empty fiber.Map")},
	"PUT /db-users/{id}/grants":    {grantsReq{}, databases.DBUser{}},
	"POST /db-users/{id}/password": {databases.SetPasswordRequest{}, databases.DBUser{}},

	"GET /health":           {nil, untyped("fiber.Map{status}")},
	"GET /logs":             {nil, []rpc.LogFile{}},
	"GET /logs/{id}":        {nil, untyped("fiber.Map{lines}")},
	"GET /logs/{id}/stream": {nil, untyped("text/event-stream of log lines")},

	"GET /monitoring/channels":            {nil, []monitoring.Channel{}},
	"POST /monitoring/channels":           {monitoring.ChannelInput{}, monitoring.Channel{}},
	"PUT /monitoring/channels/{id}":       {monitoring.ChannelInput{}, monitoring.Channel{}},
	"DELETE /monitoring/channels/{id}":    {nil, untyped("empty fiber.Map")},
	"POST /monitoring/channels/{id}/test": {nil, monitoring.ChannelTest{}},
	"GET /monitoring/settings":            {nil, monitoring.Settings{}},
	"PUT /monitoring/settings":            {monitoring.Settings{}, monitoring.Settings{}},
	"GET /monitoring/status":              {nil, monitoring.Status{}},

	"GET /nginx/files":             {nil, []rpc.NginxFile{}},
	"GET /nginx/files/content":     {nil, rpc.NginxFileReadResult{}},
	"PUT /nginx/files/content":     {nginxFileReq{}, rpc.NginxFileReadResult{}},
	"POST /nginx/files/test":       {nginxFileReq{}, untyped("fiber.Map{ok, output}")},
	"GET /nginx/snippets":          {nil, []rpc.NginxSnippetInfo{}},
	"POST /nginx/snippets/preview": {snippetReq{}, rpc.NginxSnippetResult{}},
	"GET /openapi.json":            {nil, untyped("this document, not enveloped")},

	"GET /php":                                 {nil, untyped("fiber.Map{versions, default, ...}")},
	"POST /php/install":                        {phpInstallReq{}, untyped("fiber.Map{job, version}")},
	"GET /php/legacy":                          {nil, rpc.PHPLegacyResult{}},
	"DELETE /php/{version}":                    {nil, untyped("fiber.Map{job, version}")},
	"POST /php/{version}/default":              {nil, untyped("fiber.Map{version}")},
	"GET /php/{version}/extensions":            {nil, rpc.PHPExtListResult{}},
	"POST /php/{version}/extensions":           {extReq{}, untyped("fiber.Map{job, extensions}")},
	"DELETE /php/{version}/extensions/{ext}":   {nil, untyped("fiber.Map{job}")},
	"PUT /php/{version}/ini":                   {iniReq{}, phpVersion{}},
	"GET /php/{version}/packages":              {nil, packages.Catalog{}},
	"POST /php/{version}/packages":             {phpPackageReq{}, rpc.ToolRunResult{}},
	"DELETE /php/{version}/packages/{package}": {nil, rpc.ToolRunResult{}},

	"GET /search": {nil, []SearchResult{}},

	"GET /security/audit":               {nil, []AuditEntry{}},
	"GET /security/bans":                {nil, []auth.IPBan{}},
	"DELETE /security/bans/{ip}":        {nil, untyped("empty fiber.Map")},
	"GET /security/fail2ban":            {nil, untyped("helper result passed through")},
	"POST /security/fail2ban/ban":       {untyped("inline struct{jail, ip}"), untyped("empty fiber.Map")},
	"POST /security/fail2ban/unban":     {untyped("inline struct{jail, ip}"), untyped("empty fiber.Map")},
	"GET /security/firewall":            {nil, untyped("helper result passed through")},
	"GET /security/ssh":                 {nil, hostsecurity.SSHStatus{}},
	"PUT /security/ssh":                 {hostsecurity.SSHArgs{}, hostsecurity.Pending{}},
	"GET /security/nftables":            {nil, hostsecurity.NFTStatus{}},
	"PUT /security/nftables":            {hostsecurity.NFTArgs{}, hostsecurity.Pending{}},
	"POST /security/change/finish":      {hostsecurity.FinishArgs{}, struct{}{}},
	"GET /security/probes":              {nil, hostsecurity.Probes{}},
	"GET /security/probes/findings":     {nil, hostsecurity.ProbeMonitorStatus{}},
	"PUT /security/probes/monitor":      {hostsecurity.ProbeMonitorConfig{}, hostsecurity.ProbeMonitorStatus{}},
	"POST /security/probes/action":      {hostsecurity.ProbeFindingAction{}, hostsecurity.ProbeMonitorStatus{}},
	"PUT /security/probes":              {hostsecurity.Probes{}, hostsecurity.Probes{}},
	"GET /security/clamav":              {nil, hostsecurity.ClamAVStatus{}},
	"PUT /security/clamav":              {hostsecurity.ClamAVConfig{}, hostsecurity.ClamAVStatus{}},
	"POST /security/clamav/install":     {nil, rpc.ToolRunResult{}},
	"POST /security/clamav/update":      {nil, rpc.ToolRunResult{}},
	"POST /security/clamav/scan":        {hostsecurity.ClamAVScanArgs{}, rpc.ToolRunResult{}},
	"GET /security/clamav/jobs/{id}":    {nil, rpc.ClamAVJobResult{}},
	"GET /security/clamav/reports/{id}": {nil, hostsecurity.ClamAVFindingPage{}},
	"GET /security/sessions":            {nil, []auth.SessionInfo{}},
	"DELETE /security/sessions/{id}":    {nil, untyped("empty fiber.Map")},
	"GET /security/tokens":              {nil, []auth.APIToken{}},
	"POST /security/tokens":             {createTokenReq{}, createdToken{}},
	"DELETE /security/tokens/{id}":      {nil, untyped("empty fiber.Map")},

	"GET /services":                  {nil, []rpc.Service{}},
	"POST /services/{unit}/test":     {nil, rpc.SvcTestResult{}},
	"POST /services/{unit}/{action}": {nil, rpc.Service{}},

	"GET /sites":                               {nil, []Site{}},
	"POST /sites":                              {siteReq{}, Site{}},
	"POST /sites/import":                       {importReq{}, []Site{}},
	"GET /sites/importable":                    {nil, []rpc.ScannedSite{}},
	"GET /sites/{id}":                          {nil, siteDetail{}},
	"PUT /sites/{id}":                          {siteReq{}, Site{}},
	"DELETE /sites/{id}":                       {nil, siteRemoval{}},
	"GET /sites/{id}/cron":                     {nil, []CronEntry{}},
	"POST /sites/{id}/cron":                    {cronReq{}, CronEntry{}},
	"PUT /sites/{id}/cron/{cid}":               {cronReq{}, CronEntry{}},
	"DELETE /sites/{id}/cron/{cid}":            {nil, untyped("empty fiber.Map")},
	"GET /sites/{id}/files":                    {nil, untyped("fiber.Map{path, entries, truncated}")},
	"DELETE /sites/{id}/files":                 {nil, untyped("empty fiber.Map")},
	"GET /sites/{id}/files/content":            {nil, untyped("fiber.Map{path, content, size, mode, modified}")},
	"PUT /sites/{id}/files/content":            {writeFileReq{}, untyped("empty fiber.Map")},
	"POST /sites/{id}/files/dir":               {pathReq{}, untyped("empty fiber.Map")},
	"POST /sites/{id}/files/rename":            {renameReq{}, untyped("empty fiber.Map")},
	"POST /sites/{id}/files/upload":            {untyped("multipart form: file, path, overwrite"), untyped("fiber.Map{path, size}")},
	"GET /sites/{id}/https":                    {nil, httpsStatus{}},
	"POST /sites/{id}/https":                   {httpsRequest{}, httpsStatus{}},
	"DELETE /sites/{id}/https":                 {nil, httpsStatus{}},
	"GET /sites/{id}/snippets":                 {nil, siteSnippetList{}},
	"PUT /sites/{id}/snippets/{name}":          {siteSnippetReq{}, snippetEnableResult{}},
	"DELETE /sites/{id}/snippets/{name}":       {nil, snippetDisableResult{}},
	"POST /sites/{id}/snippets/{name}/preview": {siteSnippetReq{}, rpc.NginxSnippetResult{}},
	"POST /sites/{id}/vhost/reset":             {nil, untyped("fiber.Map{warning, warning_message}")},
	"PUT /sites/{id}/www":                      {wwwReq{}, Site{}},

	"GET /system/env":                    {nil, untyped("fiber.Map{os, family, db, php}")},
	"GET /system/metrics":                {nil, sysinfo.Metrics{}},
	"GET /system/packages":               {nil, packages.Status{}},
	"POST /system/packages/check":        {nil, packages.Status{}},
	"GET /system/packages/system":        {nil, packages.Status{}},
	"POST /system/packages/system/check": {nil, packages.Status{}},
	"POST /system/packages/upgrade":      {packageUpgradeReq{}, untyped("fiber.Map{job, tool}")},
	"GET /system/rules":                  {nil, systemRulesResponse{}},
	"GET /system/timezone":               {nil, rpc.TimezoneInfo{}},
	"PUT /system/timezone":               {timezoneReq{}, rpc.TimezoneInfo{}},
	"GET /system/acme-email":             {nil, rpc.ACMEEmailInfo{}},
	"PUT /system/acme-email":             {acmeEmailReq{}, rpc.ACMEEmailInfo{}},
	"GET /system/version":                {nil, releaseStatus{}},
	"POST /system/version/check":         {untyped("inline struct{mode}"), releaseStatus{}},
	"GET /system/version/notes":          {nil, releaseNotes{}},
	"POST /system/version/update":        {update.ReleaseApproval{}, selfUpdateStart{}},
	"GET /system/version/update/{id}":    {nil, rpc.SelfUpdateStatus{}},

	"GET /tools":                 {nil, []toolDef{}},
	"GET /tools/jobs":            {nil, []rpc.ToolJob{}},
	"GET /tools/jobs/{id}":       {nil, rpc.ToolStatusResult{}},
	"GET /tools/jobs/{id}/https": {nil, toolHTTPSStatus{}},
	"GET /tools/jobs/{id}/site":  {nil, appSiteStatus{}},
	"POST /tools/{tool}/run":     {toolRunReq{}, untyped("fiber.Map{job, tool}")},

	"GET /users":                {nil, []auth.ManagedUser{}},
	"POST /users":               {createUserReq{}, createdUser{}},
	"PATCH /users/{id}":         {updateUserReq{}, auth.ManagedUser{}},
	"DELETE /users/{id}":        {nil, untyped("empty fiber.Map")},
	"POST /users/{id}/password": {resetPasswordReq{}, untyped("fiber.Map{password}")},
}

// contractGoOnly lists JSON fields a Go type sends or accepts that the spec
// deliberately leaves out, keyed "<Go type>.<json name>", with the reason.
var contractGoOnly = map[string]string{
	// Set only on the response to a creation with a database (omitempty);
	// POST /sites describes it in its own response schema
	// (SiteDatabaseCredentials), every other Site response omits it.
	"server.Site.database": "creation-only credentials, described by POST /sites",
	// The helper's host registry id of a scanned vhost rides along in the
	// helper struct; the panel keeps a site's host id internal (Site.hostID)
	// and no client needs it.
	"rpc.ScannedSite.host_id": "host registry id, internal to the panel",
	// Credentials travel in "secrets" (TargetSecrets) and are never returned:
	// MergeTarget drops any smuggled into config and responses carry
	// WithoutSecrets. The fields exist because the helper gets one spec.
	"rpc.TargetSpec.password":    "credential, sent in secrets and never returned",
	"rpc.TargetSpec.private_key": "credential, sent in secrets and never returned",
	"rpc.TargetSpec.secret_key":  "credential, sent in secrets and never returned",
	// Tool comes from the URL path and CreationKey is generated server-side
	// when embedding rpc.ToolRunArgs into toolRunReq.
	"server.toolRunReq.tool":         "supplied by the {tool} path parameter",
	"server.toolRunReq.creation_key": "generated server-side for app installs",
}

// contractSpecOnly lists spec properties no Go field carries, keyed
// "<Go type>.<json name>", with the reason.
var contractSpecOnly = map[string]string{}

// TestOpenAPIMatchesGoTypes compares, for every operation, the property
// names of the spec's request and response schemas (and the request's
// required list) with the json tags of the Go types in apiContracts,
// following nested objects and arrays.
func TestOpenAPIMatchesGoTypes(t *testing.T) {
	doc := loadSpec(t)
	ck := &contractChecker{doc: doc}
	seen := map[string]bool{}
	for p, item := range doc["paths"].(map[string]any) {
		for m, raw := range item.(map[string]any) {
			key := strings.ToUpper(m) + " " + p
			seen[key] = true
			c, ok := apiContracts[key]
			if !ok {
				ck.errf("%s: no apiContracts row; name the Go types of its bodies", key)
				continue
			}
			op := raw.(map[string]any)
			ck.request(key, op, c.req)
			ck.response(key, op, c.resp)
		}
	}
	for key := range apiContracts {
		if !seen[key] {
			ck.errf("%s: apiContracts row for an operation openapi.json does not have", key)
		}
	}
	for k := range contractGoOnly {
		if !ck.usedAllow[k] {
			ck.errf("contractGoOnly[%q] is never needed; drop it", k)
		}
	}
	for k := range contractSpecOnly {
		if !ck.usedAllow[k] {
			ck.errf("contractSpecOnly[%q] is never needed; drop it", k)
		}
	}
	if ck.compared < 80 {
		t.Errorf("only %d bodies compared with a Go type; the table or the walk is broken", ck.compared)
	}
	sort.Strings(ck.errs)
	for _, e := range ck.errs {
		t.Error(e)
	}
}

type contractChecker struct {
	doc       map[string]any
	errs      []string
	compared  int
	usedAllow map[string]bool
}

func (ck *contractChecker) errf(format string, a ...any) {
	ck.errs = append(ck.errs, fmt.Sprintf(format, a...))
}

func (ck *contractChecker) request(key string, op map[string]any, goType any) {
	body, has := op["requestBody"].(map[string]any)
	switch v := goType.(type) {
	case nil:
		if has {
			ck.errf("%s: the spec has a request body, apiContracts says none", key)
		}
		return
	case untyped:
		if !has {
			ck.errf("%s: the handler reads a body (%s) the spec does not describe", key, v)
		}
		return
	}
	if !has {
		ck.errf("%s: the handler binds %T, the spec has no request body", key, goType)
		return
	}
	body = ck.deref(body)
	schema := jsonSchemaOf(body)
	if schema == nil {
		ck.errf("%s: request body has no application/json schema", key)
		return
	}
	ck.compared++
	ck.compare(key+" request", schema, reflect.TypeOf(goType), true, 0)
}

func (ck *contractChecker) response(key string, op map[string]any, goType any) {
	resp := ck.success(op)
	switch v := goType.(type) {
	case nil:
		if resp != nil && resp["content"] != nil {
			ck.errf("%s: the spec has a 2xx body, apiContracts says none", key)
		}
		return
	case untyped:
		if resp == nil || resp["content"] == nil {
			ck.errf("%s: the handler answers with a body (%s) the spec does not describe", key, v)
		}
		return
	}
	if resp == nil {
		ck.errf("%s: no 2xx response in the spec", key)
		return
	}
	schema := jsonSchemaOf(resp)
	if schema == nil {
		ck.errf("%s: the handler answers %T, the 2xx response has no application/json schema", key, goType)
		return
	}
	data := ck.envelopeData(schema)
	if data == nil {
		ck.errf("%s: the 2xx response does not give the envelope's data a schema; the handler answers %T", key, goType)
		return
	}
	ck.compared++
	ck.compare(key+" response", data, reflect.TypeOf(goType), false, 0)
}

// success returns the operation's first 2xx response, $ref resolved.
func (ck *contractChecker) success(op map[string]any) map[string]any {
	responses, _ := op["responses"].(map[string]any)
	var codes []string
	for code := range responses {
		if strings.HasPrefix(code, "2") {
			codes = append(codes, code)
		}
	}
	if len(codes) == 0 {
		return nil
	}
	sort.Strings(codes)
	r, _ := responses[codes[0]].(map[string]any)
	return ck.deref(r)
}

func jsonSchemaOf(withContent map[string]any) map[string]any {
	content, _ := withContent["content"].(map[string]any)
	mt, _ := content["application/json"].(map[string]any)
	s, _ := mt["schema"].(map[string]any)
	return s
}

// envelopeData returns the schema of "data" in a response envelope:
// allOf[Envelope, {properties: {data}}] or an inline {properties: {data}}.
func (ck *contractChecker) envelopeData(s map[string]any) map[string]any {
	if parts, ok := s["allOf"].([]any); ok {
		for _, p := range parts {
			if d := ck.envelopeData(p.(map[string]any)); d != nil {
				return d
			}
		}
		return nil
	}
	props, _ := s["properties"].(map[string]any)
	d, _ := props["data"].(map[string]any)
	return d
}

// deref follows $ref chains.
func (ck *contractChecker) deref(s map[string]any) map[string]any {
	for s != nil {
		ref, ok := s["$ref"].(string)
		if !ok {
			return s
		}
		var cur any = ck.doc
		for _, seg := range strings.Split(strings.TrimPrefix(ref, "#/"), "/") {
			cur = cur.(map[string]any)[seg]
		}
		s, _ = cur.(map[string]any)
	}
	return s
}

// resolve follows $ref and drops the null branch of a nullable oneOf/anyOf.
// It returns nil for a union of several non-null shapes.
func (ck *contractChecker) resolve(s map[string]any) map[string]any {
	s = ck.deref(s)
	for _, k := range []string{"oneOf", "anyOf"} {
		alts, ok := s[k].([]any)
		if !ok {
			continue
		}
		var keep []map[string]any
		for _, a := range alts {
			a := ck.deref(a.(map[string]any))
			if a["type"] != "null" {
				keep = append(keep, a)
			}
		}
		if len(keep) != 1 {
			return nil
		}
		return ck.resolve(keep[0])
	}
	return s
}

// object returns an object schema's properties and required names, merging allOf.
func (ck *contractChecker) object(s map[string]any) (props map[string]map[string]any, required map[string]bool) {
	props, required = map[string]map[string]any{}, map[string]bool{}
	var walk func(s map[string]any)
	walk = func(s map[string]any) {
		s = ck.resolve(s)
		if s == nil {
			return
		}
		if parts, ok := s["allOf"].([]any); ok {
			for _, p := range parts {
				walk(p.(map[string]any))
			}
		}
		if ps, ok := s["properties"].(map[string]any); ok {
			for n, p := range ps {
				props[n], _ = p.(map[string]any)
			}
		}
		if rs, ok := s["required"].([]any); ok {
			for _, r := range rs {
				required[r.(string)] = true
			}
		}
	}
	walk(s)
	return props, required
}

func hasType(s map[string]any, want string) bool {
	switch v := s["type"].(type) {
	case string:
		return v == want
	case []any:
		return slices.Contains(v, any(want))
	}
	return false
}

var (
	jsonMarshaler = reflect.TypeFor[json.Marshaler]()
	textMarshaler = reflect.TypeFor[encoding.TextMarshaler]()
)

// compare checks schema s against Go type t at path; request turns on the
// required-list check.
func (ck *contractChecker) compare(path string, s map[string]any, t reflect.Type, request bool, depth int) {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if depth > 8 || t.Implements(jsonMarshaler) || reflect.PointerTo(t).Implements(jsonMarshaler) ||
		t.Implements(textMarshaler) || reflect.PointerTo(t).Implements(textMarshaler) {
		return
	}
	r := ck.resolve(s)
	if r == nil {
		return // a union of several shapes: no single schema to compare
	}
	switch t.Kind() {
	case reflect.Slice, reflect.Array:
		if t.Elem().Kind() == reflect.Uint8 {
			return
		}
		items, _ := r["items"].(map[string]any)
		if !hasType(r, "array") || items == nil {
			ck.errf("%s: Go %s is a list, the spec does not describe an array of items", path, t)
			return
		}
		ck.compare(path+"[]", items, t.Elem(), request, depth+1)
	case reflect.Struct:
		ck.compareStruct(path, r, t, request, depth)
	}
}

func (ck *contractChecker) compareStruct(path string, s map[string]any, t reflect.Type, request bool, depth int) {
	props, required := ck.object(s)
	fields := jsonFields(t)
	if len(props) == 0 && len(fields) > 0 {
		ck.errf("%s: the spec leaves %s's object free-form; Go sends %s", path, t, strings.Join(slices.Sorted(mapKeys(fields)), ", "))
		return
	}
	if ck.usedAllow == nil {
		ck.usedAllow = map[string]bool{}
	}
	for name, f := range fields {
		id := t.String() + "." + name
		p, ok := props[name]
		if !ok {
			if _, allowed := contractGoOnly[id]; allowed {
				ck.usedAllow[id] = true
				continue
			}
			ck.errf("%s: Go %s has %q, the spec does not", path, t, name)
			continue
		}
		if request && f.required && !required[name] {
			ck.errf("%s: %s.%s is validate:\"required\", the spec does not list it as required", path, t, name)
		}
		ck.compare(path+"."+name, p, f.typ, request, depth+1)
	}
	for name := range props {
		if _, ok := fields[name]; ok {
			continue
		}
		id := t.String() + "." + name
		if _, allowed := contractSpecOnly[id]; allowed {
			ck.usedAllow[id] = true
			continue
		}
		ck.errf("%s: the spec has %q, Go %s does not", path, name, t)
	}
}

func mapKeys[V any](m map[string]V) func(func(string) bool) {
	return func(yield func(string) bool) {
		for k := range m {
			if !yield(k) {
				return
			}
		}
	}
}

type jsonField struct {
	typ      reflect.Type
	required bool
}

// jsonFields lists the names encoding/json uses for t's fields, flattening
// untagged embedded structs as it does (the shallower field wins).
func jsonFields(t reflect.Type) map[string]jsonField {
	out := map[string]jsonField{}
	depthOf := map[string]int{}
	var walk func(t reflect.Type, depth int)
	walk = func(t reflect.Type, depth int) {
		for i := range t.NumField() {
			f := t.Field(i)
			tag := f.Tag.Get("json")
			if tag == "-" {
				continue
			}
			name, _, _ := strings.Cut(tag, ",")
			ft := f.Type
			for ft.Kind() == reflect.Pointer {
				ft = ft.Elem()
			}
			if f.Anonymous && name == "" && ft.Kind() == reflect.Struct {
				walk(ft, depth+1)
				continue
			}
			if !f.IsExported() {
				continue
			}
			if name == "" {
				name = f.Name
			}
			if d, ok := depthOf[name]; ok && d <= depth {
				continue
			}
			depthOf[name] = depth
			out[name] = jsonField{typ: f.Type, required: slices.Contains(strings.Split(f.Tag.Get("validate"), ","), "required")}
		}
	}
	walk(t, 0)
	return out
}
