package server

import (
	"context"
	"errors"

	"github.com/gofiber/fiber/v3"

	"meow/internal/panel/api"
	"meow/internal/panel/helper/rpc"
)

// The helper validates changes against the live machine. Security controls use
// the admin session guard before any input can reach the root service.
func hostSecurityErr(err error) error {
	var he *rpc.Error
	if errors.As(err, &he) && he.Code == rpc.CodeExecFailed {
		return api.Err(fiber.StatusConflict, "security_change_failed", "the host could not apply the security change; check the Meow helper log for details")
	}
	return helperErr(err)
}

func readHostSecurity[T any](read func(context.Context) (T, error)) fiber.Handler {
	return func(c fiber.Ctx) error {
		vo, err := callHelper(toolHelperTimeout, nil, read)
		if err != nil {
			return err
		}
		return api.OK(c, vo)
	}
}

func updateHostSecurity[In, Out any](change func(context.Context, In) (Out, error)) fiber.Handler {
	return func(c fiber.Ctx) error {
		args, err := api.Bind[In](c)
		if err != nil {
			return err
		}
		vo, err := callHelper(helperTimeout, hostSecurityErr, func(ctx context.Context) (Out, error) {
			return change(ctx, args)
		})
		if err != nil {
			return err
		}
		return api.OK(c, vo)
	}
}

func runHostSecurity(start func(context.Context) error) fiber.Handler {
	return func(c fiber.Ctx) error {
		if err := callHelperVoid(toolHelperTimeout, hostSecurityErr, start); err != nil {
			return err
		}
		return api.OK(c, struct{}{})
	}
}

func hostSecurityAction[In any](change func(context.Context, In) error) fiber.Handler {
	return updateHostSecurity(func(ctx context.Context, in In) (struct{}, error) {
		return struct{}{}, change(ctx, in)
	})
}
