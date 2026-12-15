package server

import (
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"meow/internal/panel/api"
	"meow/internal/panel/helper/rpc"
)

const busyHolder = `site example.com is being changed by "meow site add example.com" (pid 42, running 3s)`

func TestBusyHelperErrorsNameTheHolder(t *testing.T) {
	se := newSiteEnv(t)
	id := se.siteWithID(t)
	for _, c := range []struct {
		helperMsg, want string
	}{
		{busyHolder, busyHolder},
		{"", "another change is still running; try again shortly"},
	} {
		se.h.fail[rpc.ActionSiteServing] = &rpc.Error{Code: rpc.CodeBusy, Message: c.helperMsg}
		upd := site("example.com")
		upd["root"] = "web"
		code, out := se.req(t, "PUT", "/api/v1/sites/"+id, upd)
		if got, msg, _ := errOf(out); code != 409 || got != "busy" || msg != c.want {
			t.Fatalf("site save with busy %q: %d %v", c.helperMsg, code, out)
		}
	}
	delete(se.h.fail, rpc.ActionSiteServing)

	for _, c := range []struct {
		helperMsg, want string
	}{
		{busyHolder, busyHolder},
		{"", "another tool is still running; wait for it to finish"},
	} {
		se.h.fail = map[string]error{rpc.ActionToolsRun: &rpc.Error{Code: rpc.CodeBusy, Message: c.helperMsg}}
		code, out := se.req(t, "POST", "/api/v1/tools/wp_install/run", map[string]any{"domain": "wp.example.com"})
		if got, msg, _ := errOf(out); code != 409 || got != "busy" || msg != c.want {
			t.Fatalf("tool run with busy %q: %d %v", c.helperMsg, code, out)
		}
	}
}

// helperErrRow pins what one mapper answers for one helper error.
type helperErrRow struct {
	ctx    string
	err    error
	status int
	code   string
	msg    string
	fields []api.FieldError
}

func he(code string) *rpc.Error { return &rpc.Error{Code: code, Message: "helper said"} }

func heField(code, field string) *rpc.Error {
	return &rpc.Error{Code: code, Field: field, Message: "helper said"}
}

func heMsg(code, msg string) *rpc.Error { return &rpc.Error{Code: code, Message: msg} }

const (
	rejected  = "the helper rejected the request"
	applyFail = "the privileged helper failed to apply the change"
)

// helperErrRows are literal: a change here is a change of the public API.
var helperErrRows = []helperErrRow{
	// Shared defaults (helperErr).
	{"helper", errors.New("dial unix: no such file"), 502, "helper_unavailable", "the privileged helper is unavailable", nil},
	{"helper", heMsg(rpc.CodeBusy, ""), 409, "busy", "another change is still running; try again shortly", nil},
	{"helper", he(rpc.CodeBusy), 409, "busy", "helper said", nil},
	{"helper", he(rpc.CodeNginxTestFailed), 422, "nginx_test_failed", "nginx rejected the configuration; the change was rolled back", nil},
	{"helper", he(rpc.CodePHPTestFailed), 422, "php_test_failed", "PHP-FPM rejected the configuration; the change was rolled back", nil},
	{"helper", heField(rpc.CodeDBExists, "db_name"), 409, "db_exists", "helper said", []api.FieldError{{Field: "db_name", Message: "helper said"}}},
	{"helper", heField(rpc.CodeDBExists, "db_user"), 409, "db_exists", "helper said", []api.FieldError{{Field: "db_user", Message: "helper said"}}},
	{"helper", he(rpc.CodeDBExists), 409, "db_exists", "the database resource already exists", nil},
	{"helper", he(rpc.CodeDBFailed), 502, "db_failed", "the database server rejected the operation", nil},
	{"helper", he(rpc.CodeSiteIdentityChanged), 409, "site_identity_changed", "The current host site differs from this panel record.", nil},
	{"helper", he(rpc.CodeVhostUserEdited), 409, "vhost_user_edited", "the site's nginx config was edited by hand; reset it to the template to let the panel manage it again", nil},
	{"helper", he(rpc.CodeConflict), 409, "vhost_conflict", "an nginx config for this domain exists that the panel does not manage; import the site first", nil},
	{"helper", he(rpc.CodeNoCert), 422, "no_certificate", "HTTPS needs an installed certificate for this domain", nil},
	{"helper", he(rpc.CodeIsolationOff), 422, "isolation_off", "isolation is not enabled; run 'sudo meow install' first", nil},
	{"helper", he(rpc.CodeSiteFilesExist), 422, "validation_failed", "validation failed", []api.FieldError{{Field: "domain", Message: "folder in /meow already has files; move or delete them first"}}},
	{"helper", he(rpc.CodeUserTaken), 422, "validation_failed", "validation failed", []api.FieldError{{Field: "user", Message: "system user name is already taken"}}},
	{"helper", he(rpc.CodeCertUnusable), 422, "cert_unusable", "helper said", nil},
	{"helper", he(rpc.CodeAppURL), 422, "app_url_failed", "helper said", nil},
	{"helper", heField(rpc.CodeInvalidArgs, "http_port"), 422, "validation_failed", "validation failed", []api.FieldError{{Field: "http_port", Message: "helper said"}}},
	{"helper", heField(rpc.CodeInvalidArgs, "https_port"), 422, "validation_failed", "validation failed", []api.FieldError{{Field: "https_port", Message: "helper said"}}},
	{"helper", heField(rpc.CodeInvalidArgs, "db_name"), 422, "validation_failed", "validation failed", []api.FieldError{{Field: "db_name", Message: "helper said"}}},
	{"helper", heField(rpc.CodeInvalidArgs, "db_user"), 422, "validation_failed", "validation failed", []api.FieldError{{Field: "db_user", Message: "helper said"}}},
	{"helper", heField(rpc.CodeInvalidArgs, "path"), 422, "helper_rejected", rejected, nil},
	{"helper", he(rpc.CodeInvalidArgs), 422, "helper_rejected", rejected, nil},
	{"helper", he(rpc.CodePathEscape), 422, "helper_rejected", rejected, nil},
	{"helper", he(rpc.CodeNotFound), 502, "helper_failed", applyFail, nil},
	{"helper", he(rpc.CodeExecFailed), 502, "helper_failed", applyFail, nil},

	// Background jobs (tools, PHP and package jobs).
	{"job", errors.New("dial unix: no such file"), 502, "helper_unavailable", "the privileged helper is unavailable", nil},
	{"job", heMsg(rpc.CodeBusy, ""), 409, "busy", "another tool is still running; wait for it to finish", nil},
	{"job", he(rpc.CodeBusy), 409, "busy", "helper said", nil},
	{"job", he(rpc.CodeNotFound), 404, "not_found", "no such job (jobs are forgotten when the helper restarts)", nil},
	{"job", he(rpc.CodeConflict), 409, "site_exists", "a site for this domain already exists; the installer only creates new sites", nil},
	{"job", he(rpc.CodeNoSite), 422, "no_site", "the domain has no site yet", nil},
	{"job", heField(rpc.CodeInvalidArgs, "domain"), 422, "validation_failed", "validation failed", []api.FieldError{{Field: "domain", Message: "helper said"}}},
	{"job", he(rpc.CodeInvalidArgs), 422, "helper_rejected", rejected, nil},
	{"job", he(rpc.CodeNginxTestFailed), 422, "nginx_test_failed", "nginx rejected the configuration; the change was rolled back", nil},
	{"job", he(rpc.CodeExecFailed), 502, "helper_failed", applyFail, nil},

	// PHP install: a job whose conflict is the version being installed.
	{"php_install", he(rpc.CodeConflict), 409, "already_installed", "helper said", nil},
	{"php_install", he(rpc.CodeNotFound), 404, "not_found", "no such job (jobs are forgotten when the helper restarts)", nil},
	{"php_install", heMsg(rpc.CodeBusy, ""), 409, "busy", "another tool is still running; wait for it to finish", nil},

	// Certificates.
	{"cert", heField(rpc.CodeCertInvalid, "cert"), 422, "validation_failed", "validation failed", []api.FieldError{{Field: "cert", Message: "helper said"}}},
	{"cert", heField(rpc.CodeCertInvalid, "key"), 422, "validation_failed", "validation failed", []api.FieldError{{Field: "key", Message: "helper said"}}},
	{"cert", he(rpc.CodeCertInvalid), 422, "cert_invalid", "the certificate was rejected", nil},
	{"cert", heMsg(rpc.CodeACMEFailed, rpc.ACMEReasonRateLimited), 429, "acme_failed", "the certificate authority rate limit was hit; try again later", nil},
	{"cert", heMsg(rpc.CodeACMEFailed, rpc.ACMEReasonChallenge), 422, "acme_failed", "domain validation failed; check DNS for the domain and any www alias, and make sure port 80 is reachable", nil},
	{"cert", heMsg(rpc.CodeACMEFailed, rpc.ACMEReasonMissing), 422, "certbot_missing", "Certbot is missing. Install the certbot package on the server, then retry.", nil},
	{"cert", heMsg(rpc.CodeACMEFailed, rpc.ACMEReasonDNS), 422, "acme_failed", "the certificate authority could not resolve the domain or a CAA record forbids issuance", nil},
	{"cert", he(rpc.CodeACMEFailed), 502, "acme_failed", "the certificate authority could not issue the certificate", nil},
	{"cert", heMsg(rpc.CodeBusy, ""), 409, "busy", "another certificate operation is still running; try again shortly", nil},
	{"cert", he(rpc.CodeBusy), 409, "busy", "helper said", nil},
	{"cert", he(rpc.CodeTimeout), 504, "timeout", "the certificate operation timed out", nil},
	{"cert", he(rpc.CodeNotFound), 404, "not_found", "certificate not found", nil},
	{"cert", he(rpc.CodeNoSite), 422, "no_site", "the domain has no active site", nil},
	{"cert", he(rpc.CodeCertInUse), 422, "in_use", "the certificate is in use by the site", nil},
	{"cert", he(rpc.CodeACMEExists), 422, "acme_exists", "a Let's Encrypt certificate exists for this domain; remove it before uploading one", nil},
	{"cert", he(rpc.CodeCustomExists), 422, "custom_exists", "a custom certificate exists for this domain; remove it before requesting Let's Encrypt", nil},
	{"cert", he(rpc.CodeNoDocRoot), 422, "no_docroot", "the site's document root does not exist", nil},
	{"cert", he(rpc.CodeNotACME), 422, "not_acme", "only Let's Encrypt certificates can be renewed", nil},
	{"cert", he(rpc.CodeNginxTestFailed), 422, "nginx_test_failed", "nginx rejected the configuration; the change was rolled back", nil},
	{"cert", he(rpc.CodeInvalidArgs), 422, "helper_rejected", rejected, nil},

	// File manager.
	{"file", he(rpc.CodeNotFound), 404, "not_found", "file or folder not found", nil},
	{"file", he(rpc.CodeExists), 409, "exists", "a file or folder with that name already exists", nil},
	{"file", he(rpc.CodeNotEmpty), 409, "not_empty", "the folder is not empty", nil},
	{"file", he(rpc.CodeTooLarge), 413, "too_large", "the file is too large", nil},
	{"file", he(rpc.CodeBadRequest), 413, "too_large", "the file is too large", nil},
	{"file", he(rpc.CodeBinary), 415, "binary", "this is not a text file", nil},
	{"file", he(rpc.CodePathEscape), 422, "path_escape", "the path leaves the site directory", nil},
	{"file", he(rpc.CodeInvalidArgs), 422, "invalid_target", "that is not possible for this path", nil},
	{"file", heField(rpc.CodeInvalidArgs, "http_port"), 422, "invalid_target", "that is not possible for this path", nil},
	{"file", heMsg(rpc.CodeBusy, ""), 409, "busy", "another change is still running; try again shortly", nil},
	{"file", he(rpc.CodeIO), 502, "helper_failed", applyFail, nil},

	// nginx editor and snippets.
	{"nginx", he(rpc.CodeNginxTestFailed), 422, "nginx_test_failed", "helper said", nil},
	{"nginx", he(rpc.CodeInvalidArgs), 422, "invalid_config", "helper said", nil},
	{"nginx", he(rpc.CodeTooLarge), 413, "too_large", "the file is over 1 MiB", nil},
	{"nginx", he(rpc.CodeBinary), 422, "not_text", "the file is not valid UTF-8 text", nil},
	{"nginx", he(rpc.CodeNotFound), 404, "not_found", "no such nginx file", nil},
	{"nginx", he(rpc.CodeConflict), 409, "conflict", "helper said", nil},
	{"nginx", he(rpc.CodePathEscape), 422, "helper_rejected", "the file is not a regular file inside the nginx config", nil},
	{"nginx", he(rpc.CodeVhostUserEdited), 409, "vhost_user_edited", "the site's nginx config was edited by hand; reset it to the template to let the panel manage it again", nil},
	{"nginx", he(rpc.CodeIO), 502, "helper_failed", applyFail, nil},

	// Logs.
	{"log", he(rpc.CodeNotFound), 404, "not_found", "log not found", nil},
	{"log", he(rpc.CodeInvalidArgs), 422, "helper_rejected", rejected, nil},
	{"log", he(rpc.CodePathEscape), 422, "log_unreadable", "the log file cannot be read", nil},
	{"log", he(rpc.CodeIO), 422, "log_unreadable", "the log file cannot be read", nil},
	{"log", he(rpc.CodeExecFailed), 502, "helper_failed", applyFail, nil},

	// Cron.
	{"cron", he(rpc.CodeInvalidArgs), 422, "helper_rejected", "the helper rejected the cron entry", nil},
	{"cron", heField(rpc.CodeInvalidArgs, "http_port"), 422, "helper_rejected", "the helper rejected the cron entry", nil},
	{"cron", he(rpc.CodeNotFound), 502, "helper_failed", applyFail, nil},

	// Database remote access.
	{"db_network", he(rpc.CodeDBNetworkNotTaken), 502, "db_network_not_taken", "the database server did not take the setting; the previous setting was restored", nil},
	{"db_network", he(rpc.CodeDBNetworkEdited), 409, "db_network_edited", "the database network option file was edited by hand; the panel leaves it alone", nil},
	{"db_network", heMsg(rpc.CodeBusy, ""), 409, "busy", "another change is still running; try again shortly", nil},
	{"db_network", he(rpc.CodeExecFailed), 502, "helper_failed", applyFail, nil},

	// Fail2ban ban and unban.
	{"fail2ban", he(rpc.CodeInvalidArgs), 422, "invalid_args", "helper said", nil},
	{"fail2ban", he(rpc.CodeExecFailed), 502, "exec_failed", "Fail2ban could not apply the change. Check the service and jail.", nil},
	{"fail2ban", he(rpc.CodeNotFound), 502, "helper_failed", applyFail, nil},

	// Timezone.
	{"timezone", he(rpc.CodeInvalidArgs), 422, "validation_failed", "validation failed", []api.FieldError{{Field: "zone", Message: "is not a timezone this server knows"}}},
	{"timezone", he(rpc.CodeExecFailed), 502, "helper_failed", applyFail, nil},

	// Host security.
	{"host_security", he(rpc.CodeExecFailed), 409, "security_change_failed", "the host could not apply the security change; check the Meow helper log for details", nil},
	{"host_security", he(rpc.CodeConflict), 409, "security_conflict", "helper said", nil},
	{"host_security", heField(rpc.CodeInvalidArgs, "extended_signatures"), 422, rpc.CodeInvalidArgs, "helper said", []api.FieldError{{Field: "extended_signatures", Message: "helper said"}}},
	{"host_security", he(rpc.CodeInvalidArgs), 422, "helper_rejected", rejected, nil},
	{"host_security", heMsg(rpc.CodeBusy, ""), 409, "busy", "another change is still running; try again shortly", nil},

	// ClamAV report.
	{"clamav_report", he(rpc.CodeNotFound), 404, "not_found", "no such ClamAV report", nil},
	{"clamav_report", he(rpc.CodeExecFailed), 502, "helper_failed", applyFail, nil},

	// Self-update status.
	{"self_update_status", he(rpc.CodeNotFound), 404, "not_found", "release attempt not found", nil},
	{"self_update_status", he(rpc.CodeExecFailed), 502, "helper_failed", applyFail, nil},
}

var helperErrMappers = map[string]func(error) error{
	"helper":      helperErr,
	"job":         asyncJobErr,
	"php_install": phpInstallErr,
	"cert":        certErr,
	"file":        fileErr,
	"nginx":       nginxErr,
	"log":         logErr,
	"cron":        cronErr,
	"db_network":  remoteAccessErr,
	"fail2ban":           fail2banErr,
	"timezone":           timezoneErr,
	"host_security":      hostSecurityErr,
	"clamav_report":      clamAVReportErr,
	"self_update_status": selfUpdateStatusErr,
}

func TestHelperErrTable(t *testing.T) {
	for _, r := range helperErrRows {
		m, ok := helperErrMappers[r.ctx]
		if !ok {
			t.Fatalf("no mapper %q", r.ctx)
		}
		var ae *api.Error
		if !errors.As(m(r.err), &ae) {
			t.Errorf("%s %v: not an API error", r.ctx, r.err)
			continue
		}
		fields := ae.Fields
		if len(fields) == 0 {
			fields = nil
		}
		if ae.Status != r.status || ae.Code != r.code || ae.Message != r.msg || !reflect.DeepEqual(fields, r.fields) {
			t.Errorf("%s %v -> %d %s %q %v, want %d %s %q %v", r.ctx, r.err, ae.Status, ae.Code, ae.Message, fields, r.status, r.code, r.msg, r.fields)
		}
	}
}

// helperErrGeneric lists the helper codes with no shared default: outside
// the feature contexts that name them in helperTable they become the
// generic 502 helper_failed.
var helperErrGeneric = []string{
	rpc.CodeBadRequest, rpc.CodeForbidden, rpc.CodeUnknownAction, rpc.CodeExecFailed,
	rpc.CodeDBDropUnknown, rpc.CodeDBNetworkNotTaken, rpc.CodeDBNetworkEdited,
	rpc.CodeCertInvalid, rpc.CodeACMEFailed, rpc.CodeNoSite, rpc.CodeCertInUse,
	rpc.CodeACMEExists, rpc.CodeCustomExists, rpc.CodeNoDocRoot, rpc.CodeNotACME,
	rpc.CodeNotFound, rpc.CodeExists, rpc.CodeNotEmpty, rpc.CodeTooLarge, rpc.CodeBinary,
	rpc.CodeBadPassphrase, rpc.CodeBadArchive, rpc.CodeNoSpace, rpc.CodeTimeout,
	rpc.CodeIO, rpc.CodeInternal,
	rpc.CodePHPInUse, // a job's error code, never an rpc.Error
}

// protocolCodes reads every Code* constant declared in rpc/protocol.go.
func protocolCodes(t *testing.T) map[string]string {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), "../helper/rpc/protocol.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	codes := map[string]string{} // value -> name
	for _, d := range f.Decls {
		g, ok := d.(*ast.GenDecl)
		if !ok || g.Tok != token.CONST {
			continue
		}
		for _, spec := range g.Specs {
			vs := spec.(*ast.ValueSpec)
			for i, n := range vs.Names {
				if !strings.HasPrefix(n.Name, "Code") || i >= len(vs.Values) {
					continue
				}
				lit, ok := vs.Values[i].(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING {
					t.Fatalf("%s is not a string literal", n.Name)
				}
				v, _ := strconv.Unquote(lit.Value)
				codes[v] = n.Name
			}
		}
	}
	if len(codes) < 40 {
		t.Fatalf("found only %d codes in protocol.go", len(codes))
	}
	return codes
}

// TestHelperErrCodesAreClassified: every helper error code has a shared
// default or is listed as generic, never both, and every code helperTable
// names exists.
func TestHelperErrCodesAreClassified(t *testing.T) {
	codes := protocolCodes(t)
	generic := map[string]bool{}
	for _, c := range helperErrGeneric {
		if generic[c] {
			t.Errorf("%s listed twice as generic", c)
		}
		generic[c] = true
	}
	for v, name := range codes {
		_, shared := helperTable[hcShared][v]
		switch {
		case shared && generic[v]:
			t.Errorf("rpc.%s has a shared default and is listed as generic", name)
		case !shared && !generic[v]:
			t.Errorf("rpc.%s has no shared default and is not listed as generic; add it to one", name)
		}
	}
	for c := range generic {
		if _, ok := codes[c]; !ok {
			t.Errorf("generic code %q is not declared in protocol.go", c)
		}
	}
	for ctx, rules := range helperTable {
		for c := range rules {
			if _, ok := codes[c]; !ok {
				t.Errorf("helperTable[%s] maps %q, which protocol.go does not declare", ctx, c)
			}
		}
	}
}

// TestHelperErrTableIsPinned: every context has a mapper and every
// (context, code) rule at least one literal row in helperErrRows.
func TestHelperErrTableIsPinned(t *testing.T) {
	for ctx := range helperTable {
		if _, ok := helperErrMappers[string(ctx)]; !ok {
			t.Errorf("context %s has no mapper in helperErrMappers", ctx)
		}
	}
	for name := range helperErrMappers {
		if _, ok := helperTable[helperCtx(name)]; !ok {
			t.Errorf("mapper %s has no context in helperTable", name)
		}
	}
	for ctx, base := range helperBase {
		if _, ok := helperTable[base]; !ok {
			t.Errorf("base context %s is not in helperTable", base)
		}
		for c, n := base, 0; c != hcShared; c, n = helperBase[c], n+1 {
			if c == "" {
				break
			}
			if n > len(helperTable) {
				t.Fatalf("helperBase loops from %s", ctx)
			}
		}
	}
	pinned := map[helperCtx]map[string]bool{}
	for _, r := range helperErrRows {
		var he *rpc.Error
		if errors.As(r.err, &he) {
			if pinned[helperCtx(r.ctx)] == nil {
				pinned[helperCtx(r.ctx)] = map[string]bool{}
			}
			pinned[helperCtx(r.ctx)][he.Code] = true
		}
	}
	for ctx, rules := range helperTable {
		for c := range rules {
			if !pinned[ctx][c] {
				t.Errorf("helperTable[%s][%s] has no row in helperErrRows", ctx, c)
			}
		}
	}
}
