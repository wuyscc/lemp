package server

import (
	"context"

	"github.com/gofiber/fiber/v3"

	"meow/internal/panel/api"
	"meow/internal/panel/helper/rpc"
)

type timezoneReq struct {
	Zone string `json:"zone" validate:"required,max=64"`
}

// getTimezone answers the server's timezone and the names it accepts.
func getTimezone(h *rpc.Client) fiber.Handler {
	return func(c fiber.Ctx) error {
		if h == nil {
			return api.Err(fiber.StatusBadGateway, "helper_unavailable", "the privileged helper is unavailable")
		}
		info, err := callHelper(toolHelperTimeout, nil, h.Timezone)
		if err != nil {
			return err
		}
		return api.OK(c, info)
	}
}

// setTimezone changes the server timezone. It is session only and admin only:
// it changes the host, not a site.
func setTimezone(h *rpc.Client) fiber.Handler {
	return func(c fiber.Ctx) error {
		if h == nil {
			return api.Err(fiber.StatusBadGateway, "helper_unavailable", "the privileged helper is unavailable")
		}
		in, err := api.Bind[timezoneReq](c)
		if err != nil {
			return err
		}
		info, err := callHelper(toolHelperTimeout, func(err error) error {
			if he, ok := err.(*rpc.Error); ok && he.Code == rpc.CodeInvalidArgs {
				return api.FieldErr("zone", "is not a timezone this server knows")
			}
			return helperErr(err)
		}, func(ctx context.Context) (rpc.TimezoneInfo, error) { return h.SetTimezone(ctx, in.Zone) })
		if err != nil {
			return err
		}
		auditOf(c).note("timezone %s", allowlisted(info.Zone)) // a zone the helper listed, never free text
		return api.OK(c, info)
	}
}
