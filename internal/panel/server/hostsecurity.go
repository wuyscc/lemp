package server

import (
	"context"
	"strconv"

	"github.com/gofiber/fiber/v3"

	"meow/internal/core/hostsecurity"
	"meow/internal/panel/api"
	"meow/internal/panel/helper/rpc"
)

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

func runHostSecurity(start func(context.Context) (rpc.ToolRunResult, error)) fiber.Handler {
	return func(c fiber.Ctx) error {
		job, err := callHelper(toolHelperTimeout, hostSecurityErr, start)
		if err != nil {
			return err
		}
		return api.OK(c, job)
	}
}

func hostSecurityAction[In any](change func(context.Context, In) error) fiber.Handler {
	return updateHostSecurity(func(ctx context.Context, in In) (struct{}, error) {
		return struct{}{}, change(ctx, in)
	})
}

func readClamAVReport(h *rpc.Client) fiber.Handler {
	return func(c fiber.Ctx) error {
		id := c.Params("id")
		if !hostsecurity.ValidClamAVReportID(id) {
			return api.Err(fiber.StatusNotFound, "not_found", "no such ClamAV report")
		}
		offset := 0
		if value := c.Query("offset"); value != "" {
			var err error
			offset, err = strconv.Atoi(value)
			if err != nil || offset < 0 {
				return api.FieldErr("offset", "must be a non-negative integer")
			}
		}
		page, err := callHelper(toolHelperTimeout, clamAVReportErr, func(ctx context.Context) (hostsecurity.ClamAVFindingPage, error) {
			return h.ClamAVReport(ctx, hostsecurity.ClamAVReportArgs{ID: id, Offset: offset})
		})
		if err != nil {
			return err
		}
		return api.OK(c, page)
	}
}
