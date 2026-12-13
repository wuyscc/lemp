package server

import (
	"context"
	"time"

	"github.com/gofiber/fiber/v3"

	"meow/internal/core/packages"
	"meow/internal/panel/api"
	"meow/internal/panel/helper/rpc"
)

func (s *sites) phpPackages(c fiber.Ctx) error {
	if s.h == nil {
		return api.Err(fiber.StatusBadGateway, "helper_unavailable", "the privileged helper is unavailable")
	}
	version := c.Params("version")
	if _, err := s.phpVersion(version); err != nil {
		return err
	}
	result, err := callHelper(helperTimeout, nil, func(ctx context.Context) (out packages.Catalog, err error) {
		err = s.h.Call(ctx, rpc.ActionPHPPackages, rpc.PHPVersionArgs{PHP: version}, &out)
		return
	})
	if err != nil {
		return err
	}
	return api.OK(c, result)
}

type phpPackageReq struct {
	Package string `json:"package" validate:"required"`
}

func (s *sites) addPHPPackage(c fiber.Ctx) error {
	input, err := api.Bind[phpPackageReq](c)
	if err != nil {
		return err
	}
	return s.changePHPPackage(c, input.Package, false)
}

func (s *sites) removePHPPackage(c fiber.Ctx) error {
	return s.changePHPPackage(c, c.Params("package"), true)
}

func (s *sites) changePHPPackage(c fiber.Ctx, name string, remove bool) error {
	if s.h == nil {
		return api.Err(fiber.StatusBadGateway, "helper_unavailable", "the privileged helper is unavailable")
	}
	version := c.Params("version")
	if _, err := s.phpVersion(version); err != nil {
		return err
	}
	if !packages.ValidName(name) {
		return api.Err(fiber.StatusUnprocessableEntity, "validation_failed", "invalid package name")
	}
	result, err := callHelper(toolHelperTimeout, asyncJobErr, func(ctx context.Context) (rpc.ToolRunResult, error) {
		input := rpc.PHPExtArgs{PHP: version, Extensions: []string{name}, ExactPackage: true}
		if remove {
			return s.h.PHPExtRemove(ctx, input)
		}
		return s.h.PHPExtAdd(ctx, input)
	})
	if err != nil {
		return err
	}
	return c.Status(fiber.StatusAccepted).JSON(api.Envelope{Data: result})
}

// packageStatus reports the package check: the LEMP packages, or every
// upgradable package with system. refresh runs the check first.
func packageStatus(h *rpc.Client, system, refresh bool) fiber.Handler {
	return func(c fiber.Ctx) error {
		if h == nil {
			return api.Err(fiber.StatusBadGateway, "helper_unavailable", "the privileged helper is unavailable")
		}
		action, timeout := rpc.ActionPackageStatus, toolHelperTimeout
		switch {
		case system && refresh:
			action, timeout = rpc.ActionPackageSystemCheck, 4*time.Minute+5*time.Second
		case system:
			action = rpc.ActionPackageSystem
		case refresh:
			action, timeout = rpc.ActionPackageCheck, 4*time.Minute+5*time.Second
		}
		result, err := callHelper(timeout, nil, func(ctx context.Context) (out packages.Status, err error) {
			err = h.Call(ctx, action, struct{}{}, &out)
			return
		})
		if err != nil {
			return err
		}
		return api.OK(c, result)
	}
}

type packageUpgradeReq struct {
	Scope string `json:"scope" validate:"required,oneof=lemp system"`
}

// upgradePackages starts a Package upgrade job in the helper. Like the tools,
// it is session only: it runs apt as root. 202 with the job id, which
// GET /tools/jobs/{id} follows.
func upgradePackages(h *rpc.Client) fiber.Handler {
	return func(c fiber.Ctx) error {
		if h == nil {
			return api.Err(fiber.StatusBadGateway, "helper_unavailable", "the privileged helper is unavailable")
		}
		in, err := api.Bind[packageUpgradeReq](c)
		if err != nil {
			return err
		}
		res, err := callHelper(toolHelperTimeout, asyncJobErr, func(ctx context.Context) (rpc.ToolRunResult, error) {
			return h.PackageUpgrade(ctx, in.Scope)
		})
		if err != nil {
			return err
		}
		auditOf(c).note("packages upgrade %s", allowlisted(in.Scope)) // validated scope, never free text
		return c.Status(fiber.StatusAccepted).JSON(api.Envelope{Data: fiber.Map{"job": res.Job, "tool": rpc.ActionPackageUpgrade}})
	}
}
