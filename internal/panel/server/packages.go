package server

import (
	"context"
	"time"

	"github.com/gofiber/fiber/v3"

	"meow/internal/core/packages"
	"meow/internal/panel/api"
	"meow/internal/panel/helper/rpc"
)

func (p *phpRuntime) packages(c fiber.Ctx) error {
	version := c.Params("version")
	if err := p.requireVersion(version); err != nil {
		return err
	}
	result, err := callHelper(helperTimeout, nil, func(ctx context.Context) (packages.Catalog, error) {
		return p.h.PHPPackages(ctx, version)
	})
	if err != nil {
		return err
	}
	return api.OK(c, result)
}

type phpPackageReq struct {
	Package string `json:"package" validate:"required"`
}

func (p *phpRuntime) addPackage(c fiber.Ctx) error {
	input, err := api.Bind[phpPackageReq](c)
	if err != nil {
		return err
	}
	return p.changePackage(c, input.Package, false)
}

func (p *phpRuntime) removePackage(c fiber.Ctx) error {
	return p.changePackage(c, c.Params("package"), true)
}

func (p *phpRuntime) changePackage(c fiber.Ctx, name string, remove bool) error {
	version := c.Params("version")
	if err := p.requireVersion(version); err != nil {
		return err
	}
	if !packages.ValidName(name) {
		return api.Err(fiber.StatusUnprocessableEntity, "validation_failed", "invalid package name")
	}
	result, err := callHelper(toolHelperTimeout, asyncJobErr, func(ctx context.Context) (rpc.ToolRunResult, error) {
		input := rpc.PHPExtArgs{PHP: version, Extensions: []string{name}, ExactPackage: true}
		if remove {
			return p.h.PHPExtRemove(ctx, input)
		}
		return p.h.PHPExtAdd(ctx, input)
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
		fn, timeout := func(ctx context.Context) (packages.Status, error) {
			return h.PackageStatus(ctx, system)
		}, toolHelperTimeout
		if refresh {
			fn, timeout = func(ctx context.Context) (packages.Status, error) {
				return h.PackageCheck(ctx, system)
			}, 4*time.Minute+5*time.Second
		}
		result, err := callHelper(timeout, nil, fn)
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
