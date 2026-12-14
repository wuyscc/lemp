package server

import (
	"context"
	"strings"

	"github.com/gofiber/fiber/v3"

	"meow/internal/panel/api"
	"meow/internal/panel/helper/rpc"
)

type acmeEmailReq struct {
	Email string `json:"email" validate:"omitempty,acme_email"`
}

func getACMEEmail(h *rpc.Client) fiber.Handler {
	return func(c fiber.Ctx) error {
		info, err := callHelper(toolHelperTimeout, nil, h.ACMEEmail)
		if err != nil {
			return err
		}
		return api.OK(c, info)
	}
}

func setACMEEmail(h *rpc.Client) fiber.Handler {
	return func(c fiber.Ctx) error {
		in, err := api.Bind[acmeEmailReq](c)
		if err != nil {
			return err
		}
		email := strings.TrimSpace(in.Email)
		info, err := callHelper(toolHelperTimeout, nil, func(ctx context.Context) (rpc.ACMEEmailInfo, error) {
			return h.SetACMEEmail(ctx, email)
		})
		if err != nil {
			return err
		}
		if info.Email == "" {
			auditOf(c).note("acme email cleared")
		} else {
			auditOf(c).note("acme email updated")
		}
		return api.OK(c, info)
	}
}
