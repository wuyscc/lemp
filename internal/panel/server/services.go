package server

import (
	"context"
	"log"
	"slices"
	"strings"

	"github.com/gofiber/fiber/v3"

	"meow/internal/core/state"
	"meow/internal/panel/api"
	"meow/internal/panel/helper/rpc"
)

// Service is one allowlisted systemd unit with its current state.
type Service struct {
	Unit   string `json:"unit"`
	Name   string `json:"name"`
	Kind   string `json:"kind"`   // nginx | php-fpm | database
	Status string `json:"status"` // active | inactive | failed | unknown
}

var serviceActions = []string{"start", "stop", "restart", "reload"}

type services struct {
	env *state.Env
	h   *rpc.Client
}

// catalogue mirrors rpc.Units(e), which is the allowlist the helper enforces.
func (s *services) catalogue(ctx context.Context) []Service {
	out := []Service{{Unit: "nginx", Name: "nginx", Kind: "nginx"}}
	phps, _ := livePHPs(ctx, s.env, s.h)
	for _, p := range phps {
		if p.FPMService != "" {
			out = append(out, Service{Unit: p.FPMService, Name: "PHP " + p.Version + " FPM", Kind: "php-fpm"})
		}
	}
	if s.env.DB.Service != "" {
		name := s.env.DB.Engine
		if name == "" {
			name = s.env.DB.Service
		}
		out = append(out, Service{Unit: s.env.DB.Service, Name: name, Kind: "database"})
	}
	return out
}

func (s *services) status(ctx context.Context, unit string) string {
	res, err := s.h.SvcControl(ctx, rpc.SvcControlArgs{Unit: unit, Op: "status"})
	if err != nil {
		log.Printf("services: status %s: %v", unit, err)
		return "unknown"
	}
	switch strings.TrimSpace(res.State) {
	case "active", "reloading", "activating":
		return "active"
	case "failed":
		return "failed"
	}
	return "inactive"
}

func (s *services) list(c fiber.Ctx) error {
	ctx, cancel := context.WithTimeout(c.Context(), helperTimeout)
	defer cancel()
	list := s.catalogue(ctx)
	for i := range list {
		list[i].Status = s.status(ctx, list[i].Unit)
	}
	return api.OK(c, list)
}

func (s *services) act(c fiber.Ctx) error {
	unit, action := c.Params("unit"), c.Params("action")
	ctx, cancel := context.WithTimeout(context.Background(), helperTimeout)
	defer cancel()
	cat := s.catalogue(ctx)
	i := slices.IndexFunc(cat, func(v Service) bool { return v.Unit == unit })
	if i < 0 {
		return api.Err(fiber.StatusNotFound, "not_found", "service not found")
	}
	if !slices.Contains(serviceActions, action) {
		return api.Err(fiber.StatusUnprocessableEntity, "invalid_action", "action must be start, stop, restart or reload")
	}
	svc := cat[i]
	if _, err := s.h.SvcControl(ctx, rpc.SvcControlArgs{Unit: unit, Op: action}); err != nil {
		log.Printf("services: %s %s: %v", action, unit, err)
		return api.Err(fiber.StatusBadGateway, "service_failed", "the service did not "+action)
	}
	svc.Status = s.status(ctx, unit)
	return api.OK(c, svc)
}

func (s *services) testConfig(c fiber.Ctx) error {
	unit := c.Params("unit")
	ctx, cancel := context.WithTimeout(c.Context(), helperTimeout)
	defer cancel()
	cat := s.catalogue(ctx)
	i := slices.IndexFunc(cat, func(v Service) bool { return v.Unit == unit })
	if i < 0 {
		return api.Err(fiber.StatusNotFound, "not_found", "service not found")
	}
	if cat[i].Kind != "nginx" && cat[i].Kind != "php-fpm" {
		return api.Err(fiber.StatusUnprocessableEntity, "unsupported_service", "config test is only supported for nginx and php-fpm")
	}
	res, err := s.h.SvcTest(ctx, unit)
	if err != nil {
		return helperErr(err)
	}
	return api.OK(c, res)
}
