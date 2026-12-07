package server

import (
	"errors"
	"log"

	"github.com/gofiber/fiber/v3"

	"meow/internal/panel/api"
	"meow/internal/panel/helper/rpc"
)

// helperErr maps helper failures to fixed API errors; the helper's message
// (command output, paths) is logged, never sent to the browser.
func helperErr(err error) error {
	log.Printf("helper call failed: %v", err)
	var he *rpc.Error
	if !errors.As(err, &he) {
		return api.Err(fiber.StatusBadGateway, "helper_unavailable", "the privileged helper is unavailable")
	}
	switch he.Code {
	case rpc.CodeNginxTestFailed:
		return api.Err(fiber.StatusUnprocessableEntity, "nginx_test_failed", "nginx rejected the configuration; the change was rolled back")
	case rpc.CodePHPTestFailed:
		return api.Err(fiber.StatusUnprocessableEntity, "php_test_failed", "PHP-FPM rejected the configuration; the change was rolled back")
	case rpc.CodeDBFailed:
		return api.Err(fiber.StatusBadGateway, "db_failed", "the database server rejected the operation")
	case rpc.CodeVhostUserEdited:
		return api.Err(fiber.StatusConflict, "vhost_user_edited", "the site's nginx config was edited by hand; reset it to the template to let the panel manage it again")
	case rpc.CodeConflict:
		return api.Err(fiber.StatusConflict, "vhost_conflict", "an nginx config for this domain exists that the panel does not manage; import the site first")
	case rpc.CodeNoCert:
		return api.Err(fiber.StatusUnprocessableEntity, "no_certificate", "HTTPS needs an installed certificate for this domain")
	case rpc.CodeInvalidArgs, rpc.CodePathEscape:
		return api.Err(fiber.StatusUnprocessableEntity, "helper_rejected", "the helper rejected the request")
	}
	return api.Err(fiber.StatusBadGateway, "helper_failed", "the privileged helper failed to apply the change")
}
