package server

import (
	"context"
	"errors"
	"log"
	"time"

	"github.com/gofiber/fiber/v3"

	"meow/internal/panel/api"
	"meow/internal/panel/helper/rpc"
	"meow/internal/panel/sealedcfg"
)

// toolHelperTimeout bounds one helper call; starting a job and reading its
// status both return immediately.
const toolHelperTimeout = 15 * time.Second

// callHelper runs fn with a detached helperTimeout/toolHelperTimeout context and
// maps any error through mapErr (defaulting to helperErr when mapErr is nil).
func callHelper[T any](timeout time.Duration, mapErr func(error) error, fn func(context.Context) (T, error)) (T, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	res, err := fn(ctx)
	if err != nil {
		var zero T
		if mapErr != nil {
			return zero, mapErr(err)
		}
		return zero, helperErr(err)
	}
	return res, nil
}

func callHelperVoid(timeout time.Duration, mapErr func(error) error, fn func(context.Context) error) error {
	_, err := callHelper(timeout, mapErr, func(ctx context.Context) (struct{}, error) {
		return struct{}{}, fn(ctx)
	})
	return err
}

// helperCtx names the feature whose helper calls a mapper serves. Each
// feature's rules in helperTable override the shared defaults for the codes
// it knows; every other code falls back to its base context (helperBase) and
// finally to hcShared, the shared defaults.
type helperCtx string

const (
	hcShared     helperCtx = "helper"      // shared defaults: site, service and database changes
	hcJob        helperCtx = "job"         // background jobs: tools, PHP and package jobs
	hcPHPInstall helperCtx = "php_install" // a job whose conflict is the version being installed
	hcCert       helperCtx = "cert"
	hcFile       helperCtx = "file"
	hcNginx      helperCtx = "nginx" // nginx editor and snippets
	hcLog        helperCtx = "log"
	hcCron       helperCtx = "cron"
	hcDBNetwork  helperCtx = "db_network"
	hcFail2ban         helperCtx = "fail2ban"
	hcTimezone         helperCtx = "timezone"
	hcHostSecurity     helperCtx = "host_security"
	hcClamAVReport     helperCtx = "clamav_report"
	hcSelfUpdateStatus helperCtx = "self_update_status"
)

// helperRule answers one helper error code. A nil answer defers to the base
// context (for a code the rule handles only in some shapes).
type helperRule func(he *rpc.Error) error

// fixedErr answers with a fixed status, code and message.
func fixedErr(status int, code, msg string) helperRule {
	return func(*rpc.Error) error { return api.Err(status, code, msg) }
}

// echoErr shows the helper's message: only for codes whose message is a
// validated name, nginx's test output or another text meant for the user.
func echoErr(status int, code string) helperRule {
	return func(he *rpc.Error) error { return api.Err(status, code, he.Message) }
}

// fieldErr is a validation failure on a fixed field.
func fieldErr(field, msg string) helperRule {
	return func(*rpc.Error) error { return api.FieldErr(field, msg) }
}

// busyRule shows the helper's busy message, which names the process holding
// the lock, or fallback when the helper sent none.
func busyRule(fallback string) helperRule {
	return func(he *rpc.Error) error {
		msg := he.Message
		if msg == "" {
			msg = fallback
		}
		return api.Err(fiber.StatusConflict, "busy", msg)
	}
}

const helperRejected = "the helper rejected the request"

// helperTable maps (feature, helper error code) to the API error. hcShared
// holds the shared default per code; a code missing there is the generic
// helper_failed. TestHelperErrCodesAreClassified keeps the codes in
// protocol.go and this table in step; TestHelperErrTable pins every answer.
var helperTable = map[helperCtx]map[string]helperRule{
	hcShared: {
		rpc.CodeBusy:            busyRule("another change is still running; try again shortly"),
		rpc.CodeNginxTestFailed: fixedErr(fiber.StatusUnprocessableEntity, "nginx_test_failed", "nginx rejected the configuration; the change was rolled back"),
		rpc.CodePHPTestFailed:   fixedErr(fiber.StatusUnprocessableEntity, "php_test_failed", "PHP-FPM rejected the configuration; the change was rolled back"),
		rpc.CodeDBExists: func(he *rpc.Error) error {
			if he.Field == "db_name" || he.Field == "db_user" {
				return &api.Error{Status: fiber.StatusConflict, Code: he.Code, Message: he.Message, Fields: []api.FieldError{{Field: he.Field, Message: he.Message}}}
			}
			return api.Err(fiber.StatusConflict, he.Code, "the database resource already exists")
		},
		rpc.CodeDBFailed:            fixedErr(fiber.StatusBadGateway, "db_failed", "the database server rejected the operation"),
		rpc.CodeSiteIdentityChanged: fixedErr(fiber.StatusConflict, "site_identity_changed", "The current host site differs from this panel record."),
		rpc.CodeVhostUserEdited:     fixedErr(fiber.StatusConflict, "vhost_user_edited", "the site's nginx config was edited by hand; reset it to the template to let the panel manage it again"),
		rpc.CodeConflict:            fixedErr(fiber.StatusConflict, "vhost_conflict", "an nginx config for this domain exists that the panel does not manage; import the site first"),
		rpc.CodeNoCert:              fixedErr(fiber.StatusUnprocessableEntity, "no_certificate", "HTTPS needs an installed certificate for this domain"),
		rpc.CodeIsolationOff:        fixedErr(fiber.StatusUnprocessableEntity, "isolation_off", "isolation is not enabled; run 'sudo meow install' first"),
		rpc.CodeSiteFilesExist:      fieldErr("domain", "folder in /meow already has files; move or delete them first"),
		rpc.CodeUserTaken:           fieldErr("user", "system user name is already taken"),
		rpc.CodeCertUnusable:        echoErr(fiber.StatusUnprocessableEntity, rpc.CodeCertUnusable),
		rpc.CodeAppURL:              echoErr(fiber.StatusUnprocessableEntity, rpc.CodeAppURL),
		rpc.CodeInvalidArgs: func(he *rpc.Error) error {
			switch he.Field {
			case "http_port", "https_port", "db_name", "db_user":
				return api.FieldErr(he.Field, he.Message)
			}
			return api.Err(fiber.StatusUnprocessableEntity, "helper_rejected", helperRejected)
		},
		rpc.CodePathEscape: fixedErr(fiber.StatusUnprocessableEntity, "helper_rejected", helperRejected),
	},
	hcJob: {
		rpc.CodeBusy:     busyRule("another tool is still running; wait for it to finish"),
		rpc.CodeNotFound: fixedErr(fiber.StatusNotFound, "not_found", "no such job (jobs are forgotten when the helper restarts)"),
		rpc.CodeConflict: fixedErr(fiber.StatusConflict, "site_exists", "a site for this domain already exists; the installer only creates new sites"),
		rpc.CodeNoSite:   fixedErr(fiber.StatusUnprocessableEntity, "no_site", "the domain has no site yet"),
		// Job argument errors carry a structured Field and a fixed Message
		// (never echoing a value), so they can be shown.
		rpc.CodeInvalidArgs: func(he *rpc.Error) error {
			if he.Field != "" {
				return api.FieldErr(he.Field, he.Message)
			}
			return nil
		},
	},
	hcPHPInstall: {
		rpc.CodeConflict: echoErr(fiber.StatusConflict, "already_installed"),
	},
	// Helper messages that are fixed tokens (cert/key reasons, ACME reasons)
	// are mapped; everything else is replaced by a fixed message.
	hcCert: {
		rpc.CodeCertInvalid: func(he *rpc.Error) error {
			if he.Field == "cert" || he.Field == "key" {
				return uploadErr(he.Field, he.Message)
			}
			return api.Err(fiber.StatusUnprocessableEntity, "cert_invalid", "the certificate was rejected")
		},
		rpc.CodeACMEFailed: func(he *rpc.Error) error {
			switch he.Message {
			case rpc.ACMEReasonRateLimited:
				return api.Err(fiber.StatusTooManyRequests, "acme_failed", "the certificate authority rate limit was hit; try again later")
			case rpc.ACMEReasonChallenge:
				return api.Err(fiber.StatusUnprocessableEntity, "acme_failed", "domain validation failed; check DNS for the domain and any www alias, and make sure port 80 is reachable")
			case rpc.ACMEReasonMissing:
				return api.Err(fiber.StatusUnprocessableEntity, "certbot_missing", "Certbot is missing. Install the certbot package on the server, then retry.")
			case rpc.ACMEReasonDNS:
				return api.Err(fiber.StatusUnprocessableEntity, "acme_failed", "the certificate authority could not resolve the domain or a CAA record forbids issuance")
			}
			return api.Err(fiber.StatusBadGateway, "acme_failed", "the certificate authority could not issue the certificate")
		},
		rpc.CodeBusy:         busyRule("another certificate operation is still running; try again shortly"),
		rpc.CodeTimeout:      fixedErr(fiber.StatusGatewayTimeout, "timeout", "the certificate operation timed out"),
		rpc.CodeNotFound:     fixedErr(fiber.StatusNotFound, "not_found", "certificate not found"),
		rpc.CodeNoSite:       fixedErr(fiber.StatusUnprocessableEntity, "no_site", "the domain has no active site"),
		rpc.CodeCertInUse:    fixedErr(fiber.StatusUnprocessableEntity, "in_use", "the certificate is in use by the site"),
		rpc.CodeACMEExists:   fixedErr(fiber.StatusUnprocessableEntity, "acme_exists", "a Let's Encrypt certificate exists for this domain; remove it before uploading one"),
		rpc.CodeCustomExists: fixedErr(fiber.StatusUnprocessableEntity, "custom_exists", "a custom certificate exists for this domain; remove it before requesting Let's Encrypt"),
		rpc.CodeNoDocRoot:    fixedErr(fiber.StatusUnprocessableEntity, "no_docroot", "the site's document root does not exist"),
		rpc.CodeNotACME:      fixedErr(fiber.StatusUnprocessableEntity, "not_acme", "only Let's Encrypt certificates can be renewed"),
	},
	// The web branches on exists, not_empty and binary.
	hcFile: {
		rpc.CodeNotFound:    fixedErr(fiber.StatusNotFound, "not_found", "file or folder not found"),
		rpc.CodeExists:      fixedErr(fiber.StatusConflict, "exists", "a file or folder with that name already exists"),
		rpc.CodeNotEmpty:    fixedErr(fiber.StatusConflict, "not_empty", "the folder is not empty"),
		rpc.CodeTooLarge:    func(*rpc.Error) error { return errTooLarge },
		rpc.CodeBadRequest:  func(*rpc.Error) error { return errTooLarge }, // an upload over the request cap
		rpc.CodeBinary:      fixedErr(fiber.StatusUnsupportedMediaType, "binary", "this is not a text file"),
		rpc.CodePathEscape:  fixedErr(fiber.StatusUnprocessableEntity, "path_escape", "the path leaves the site directory"),
		rpc.CodeInvalidArgs: fixedErr(fiber.StatusUnprocessableEntity, "invalid_target", "that is not possible for this path"),
	},
	// Unlike the defaults, nginx's own text for a failed test is shown (the
	// editor shows it), and the helper's message for rejected input
	// (validated names and variables only). The web branches on not_text.
	hcNginx: {
		rpc.CodeNginxTestFailed: echoErr(fiber.StatusUnprocessableEntity, "nginx_test_failed"),
		rpc.CodeInvalidArgs:     echoErr(fiber.StatusUnprocessableEntity, "invalid_config"),
		rpc.CodeTooLarge:        fixedErr(fiber.StatusRequestEntityTooLarge, "too_large", "the file is over 1 MiB"),
		rpc.CodeBinary:          fixedErr(fiber.StatusUnprocessableEntity, "not_text", "the file is not valid UTF-8 text"),
		rpc.CodeNotFound:        fixedErr(fiber.StatusNotFound, "not_found", "no such nginx file"),
		rpc.CodeConflict:        echoErr(fiber.StatusConflict, "conflict"),
		rpc.CodePathEscape:      fixedErr(fiber.StatusUnprocessableEntity, "helper_rejected", "the file is not a regular file inside the nginx config"),
	},
	// The web branches on 404 not_found (the log was rotated away).
	hcLog: {
		rpc.CodeNotFound:   fixedErr(fiber.StatusNotFound, "not_found", "log not found"),
		rpc.CodePathEscape: fixedErr(fiber.StatusUnprocessableEntity, "log_unreadable", "the log file cannot be read"),
		rpc.CodeIO:         fixedErr(fiber.StatusUnprocessableEntity, "log_unreadable", "the log file cannot be read"),
	},
	hcCron: {
		rpc.CodeInvalidArgs: fixedErr(fiber.StatusUnprocessableEntity, "helper_rejected", "the helper rejected the cron entry"),
	},
	hcDBNetwork: {
		rpc.CodeDBNetworkNotTaken: fixedErr(fiber.StatusBadGateway, rpc.CodeDBNetworkNotTaken, "the database server did not take the setting; the previous setting was restored"),
		rpc.CodeDBNetworkEdited:   fixedErr(fiber.StatusConflict, rpc.CodeDBNetworkEdited, "the database network option file was edited by hand; the panel leaves it alone"),
	},
	hcFail2ban: {
		rpc.CodeInvalidArgs: echoErr(fiber.StatusUnprocessableEntity, rpc.CodeInvalidArgs),
		rpc.CodeExecFailed:  fixedErr(fiber.StatusBadGateway, rpc.CodeExecFailed, "Fail2ban could not apply the change. Check the service and jail."),
	},
	hcTimezone: {
		rpc.CodeInvalidArgs: fieldErr("zone", "is not a timezone this server knows"),
	},
	hcHostSecurity: {
		rpc.CodeExecFailed: fixedErr(fiber.StatusConflict, "security_change_failed", "the host could not apply the security change; check the Meow helper log for details"),
		rpc.CodeConflict:   echoErr(fiber.StatusConflict, "security_conflict"),
		rpc.CodeInvalidArgs: func(he *rpc.Error) error {
			if he.Field != "" && he.Message != "" {
				return &api.Error{
					Status:  fiber.StatusUnprocessableEntity,
					Code:    rpc.CodeInvalidArgs,
					Message: he.Message,
					Fields:  []api.FieldError{{Field: he.Field, Message: he.Message}},
				}
			}
			return nil
		},
	},
	hcClamAVReport: {
		rpc.CodeNotFound: fixedErr(fiber.StatusNotFound, "not_found", "no such ClamAV report"),
	},
	hcSelfUpdateStatus: {
		rpc.CodeNotFound: fixedErr(fiber.StatusNotFound, "not_found", "release attempt not found"),
	},
}

// helperBase lists the contexts that extend another feature's rules rather
// than the shared defaults directly.
var helperBase = map[helperCtx]helperCtx{
	hcPHPInstall: hcJob,
}

// mapHelperErr maps a helper failure in context ctx to a fixed API error;
// the helper's message (command output, paths) is logged and reaches the
// browser only where a rule echoes it.
func mapHelperErr(ctx helperCtx, err error) error {
	log.Printf("helper call failed: %v", err)
	var he *rpc.Error
	if !errors.As(err, &he) {
		return api.Err(fiber.StatusBadGateway, "helper_unavailable", "the privileged helper is unavailable")
	}
	for c := ctx; ; {
		if rule, ok := helperTable[c][he.Code]; ok {
			if out := rule(he); out != nil {
				return out
			}
		}
		if c == hcShared {
			break
		}
		if base, ok := helperBase[c]; ok {
			c = base
		} else {
			c = hcShared
		}
	}
	return api.Err(fiber.StatusBadGateway, "helper_failed", "the privileged helper failed to apply the change")
}

// helperErr maps helper failures with the shared defaults.
func helperErr(err error) error { return mapHelperErr(hcShared, err) }

// asyncJobErr maps helper failures of background-job actions.
func asyncJobErr(err error) error { return mapHelperErr(hcJob, err) }

func phpInstallErr(err error) error   { return mapHelperErr(hcPHPInstall, err) }
func certErr(err error) error         { return mapHelperErr(hcCert, err) }
func fileErr(err error) error         { return mapHelperErr(hcFile, err) }
func nginxErr(err error) error        { return mapHelperErr(hcNginx, err) }
func logErr(err error) error          { return mapHelperErr(hcLog, err) }
func cronErr(err error) error         { return mapHelperErr(hcCron, err) }
func remoteAccessErr(err error) error { return mapHelperErr(hcDBNetwork, err) }
func fail2banErr(err error) error         { return mapHelperErr(hcFail2ban, err) }
func timezoneErr(err error) error         { return mapHelperErr(hcTimezone, err) }
func hostSecurityErr(err error) error     { return mapHelperErr(hcHostSecurity, err) }
func clamAVReportErr(err error) error     { return mapHelperErr(hcClamAVReport, err) }
func selfUpdateStatusErr(err error) error { return mapHelperErr(hcSelfUpdateStatus, err) }

// mapDomainErr translates sealedcfg.Error values from domain services into HTTP
// api.Error responses, passing non-domain errors through unchanged.
func mapDomainErr(err error) error {
	if err == nil {
		return nil
	}
	var de *sealedcfg.Error
	if !errors.As(err, &de) {
		return err
	}
	status := fiber.StatusInternalServerError
	switch de.Kind {
	case sealedcfg.KindNotFound:
		status = fiber.StatusNotFound
	case sealedcfg.KindConflict:
		status = fiber.StatusConflict
	case sealedcfg.KindValidation:
		status = fiber.StatusUnprocessableEntity
	case sealedcfg.KindUnavailable:
		status = fiber.StatusServiceUnavailable
	case sealedcfg.KindBadGateway:
		status = fiber.StatusBadGateway
	}
	var fields []api.FieldError
	if len(de.Fields) > 0 {
		fields = make([]api.FieldError, len(de.Fields))
		for i, f := range de.Fields {
			fields[i] = api.FieldError{Field: f.Field, Message: f.Message}
		}
	}
	return &api.Error{Status: status, Code: de.Code, Message: de.Message, Fields: fields}
}
