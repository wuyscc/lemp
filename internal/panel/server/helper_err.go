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

// asyncJobErr maps helper errors for background-job actions (tools and PHP
// install/extension jobs). invalid_args errors carry a structured Field and
// fixed Message (never echoing a value), so they can be shown.
func asyncJobErr(err error) error {
	var he *rpc.Error
	if !errors.As(err, &he) {
		return helperErr(err)
	}
	switch he.Code {
	case rpc.CodeBusy:
		return busyErr(he, "another tool is still running; wait for it to finish")
	case rpc.CodeNotFound:
		return api.Err(fiber.StatusNotFound, "not_found", "no such job (jobs are forgotten when the helper restarts)")
	case rpc.CodeConflict:
		return api.Err(fiber.StatusConflict, "site_exists", "a site for this domain already exists; the installer only creates new sites")
	case rpc.CodeNoSite:
		return api.Err(fiber.StatusUnprocessableEntity, "no_site", "the domain has no site yet")
	case rpc.CodeInvalidArgs:
		if he.Field != "" {
			return api.FieldErr(he.Field, he.Message)
		}
	}
	return helperErr(err)
}

// busyErr shows the helper's busy message, which names the process holding
// the lock, or fallback when the helper sent none.
func busyErr(he *rpc.Error, fallback string) error {
	msg := he.Message
	if msg == "" {
		msg = fallback
	}
	return api.Err(fiber.StatusConflict, "busy", msg)
}

// helperErr maps helper failures to fixed API errors; the helper's message
// (command output, paths) is logged, never sent to the browser. Busy errors
// are the exception: their message only names the lock and its holder.
func helperErr(err error) error {
	log.Printf("helper call failed: %v", err)
	var he *rpc.Error
	if !errors.As(err, &he) {
		return api.Err(fiber.StatusBadGateway, "helper_unavailable", "the privileged helper is unavailable")
	}
	switch he.Code {
	case rpc.CodeBusy:
		return busyErr(he, "another change is still running; try again shortly")
	case rpc.CodeNginxTestFailed:
		return api.Err(fiber.StatusUnprocessableEntity, "nginx_test_failed", "nginx rejected the configuration; the change was rolled back")
	case rpc.CodePHPTestFailed:
		return api.Err(fiber.StatusUnprocessableEntity, "php_test_failed", "PHP-FPM rejected the configuration; the change was rolled back")
	case rpc.CodeDBExists:
		if he.Field == "db_name" || he.Field == "db_user" {
			return &api.Error{Status: fiber.StatusConflict, Code: he.Code, Message: he.Message, Fields: []api.FieldError{{Field: he.Field, Message: he.Message}}}
		}
		return api.Err(fiber.StatusConflict, he.Code, "the database resource already exists")
	case rpc.CodeDBFailed:
		return api.Err(fiber.StatusBadGateway, "db_failed", "the database server rejected the operation")
	case rpc.CodeSiteIdentityChanged:
		return api.Err(fiber.StatusConflict, he.Code, "The current host site differs from this panel record.")
	case rpc.CodeVhostUserEdited:
		return api.Err(fiber.StatusConflict, "vhost_user_edited", "the site's nginx config was edited by hand; reset it to the template to let the panel manage it again")
	case rpc.CodeConflict:
		return api.Err(fiber.StatusConflict, "vhost_conflict", "an nginx config for this domain exists that the panel does not manage; import the site first")
	case rpc.CodeNoCert:
		return api.Err(fiber.StatusUnprocessableEntity, "no_certificate", "HTTPS needs an installed certificate for this domain")
	case rpc.CodeIsolationOff:
		return api.Err(fiber.StatusUnprocessableEntity, "isolation_off", "isolation is not enabled; run 'sudo meow install' first")
	case rpc.CodeSiteFilesExist:
		return api.FieldErr("domain", "folder in /meow already has files; move or delete them first")
	case rpc.CodeUserTaken:
		return api.FieldErr("user", "system user name is already taken")
	case rpc.CodeCertUnusable, rpc.CodeAppURL:
		return api.Err(fiber.StatusUnprocessableEntity, he.Code, he.Message)
	case rpc.CodeInvalidArgs:
		if he.Field == "http_port" || he.Field == "https_port" || he.Field == "db_name" || he.Field == "db_user" {
			return api.FieldErr(he.Field, he.Message)
		}
		return api.Err(fiber.StatusUnprocessableEntity, "helper_rejected", "the helper rejected the request")
	case rpc.CodePathEscape:
		return api.Err(fiber.StatusUnprocessableEntity, "helper_rejected", "the helper rejected the request")
	}
	return api.Err(fiber.StatusBadGateway, "helper_failed", "the privileged helper failed to apply the change")
}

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
