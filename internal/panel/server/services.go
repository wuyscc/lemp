package server

import (
	"context"
	"errors"
	"log"

	"github.com/gofiber/fiber/v3"

	"meow/internal/panel/api"
	"meow/internal/panel/helper/rpc"
)

type services struct {
	h *rpc.Client
}

func (s *services) list(c fiber.Ctx) error {
	ctx, cancel := context.WithTimeout(c.Context(), helperTimeout)
	defer cancel()
	var rows []rpc.Service
	if err := s.h.Call(ctx, rpc.ActionSvcList, struct{}{}, &rows); err != nil {
		return helperErr(err)
	}
	return api.OK(c, rows)
}

func (s *services) act(c fiber.Ctx) error {
	unit, action := c.Params("unit"), c.Params("action")
	ctx, cancel := context.WithTimeout(context.Background(), helperTimeout)
	defer cancel()
	res, err := s.h.SvcControl(ctx, rpc.SvcControlArgs{Unit: unit, Op: action, WithStatus: true})
	if err != nil {
		var he *rpc.Error
		if errors.As(err, &he) && he.Code == rpc.CodeInvalidArgs {
			switch he.Field {
			case "unit":
				return api.Err(fiber.StatusNotFound, "not_found", "service not found")
			case "op":
				return api.Err(fiber.StatusUnprocessableEntity, "invalid_action", "action must be start, stop, restart or reload")
			}
		}
		log.Printf("services: %s %s: %v", action, unit, err)
		return api.Err(fiber.StatusBadGateway, "service_failed", "the service did not "+action)
	}
	if res.Service == nil {
		return api.Err(fiber.StatusBadGateway, "service_failed", "the helper did not return service status")
	}
	return api.OK(c, res.Service)
}

func (s *services) testConfig(c fiber.Ctx) error {
	ctx, cancel := context.WithTimeout(c.Context(), helperTimeout)
	defer cancel()
	res, err := s.h.SvcTest(ctx, c.Params("unit"))
	if err != nil {
		var he *rpc.Error
		if errors.As(err, &he) && he.Code == rpc.CodeInvalidArgs {
			switch he.Field {
			case "unit":
				return api.Err(fiber.StatusNotFound, "not_found", "service not found")
			case "config":
				return api.Err(fiber.StatusUnprocessableEntity, "unsupported_service", "config test is only supported for nginx and php-fpm")
			}
		}
		return helperErr(err)
	}
	return api.OK(c, res)
}
