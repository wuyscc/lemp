package server

import (
	"context"
	"log"
	"strconv"

	"github.com/gofiber/fiber/v3"

	"meow/internal/core/fail2ban"
	"meow/internal/core/hostsecurity"
	"meow/internal/panel/api"
	"meow/internal/panel/helper/rpc"
)

type hostSecurity struct {
	h *rpc.Client
}

func (s *hostSecurity) fail2ban(c fiber.Ctx) error {
	return callSecurityStatus(c, "fail2ban", s.h.SecurityFail2ban)
}

func (s *hostSecurity) changeFail2ban(ban bool) fiber.Handler {
	return func(c fiber.Ctx) error {
		args, err := api.Bind[struct {
			Jail string `json:"jail" validate:"required"`
			IP   string `json:"ip" validate:"required"`
		}](c)
		if err != nil {
			return err
		}
		addr, err := fail2ban.Validate(args.Jail, args.IP)
		if err != nil {
			return api.Err(fiber.StatusUnprocessableEntity, "invalid_args", err.Error())
		}
		// Only a validated jail and canonical IP enter the audit record.
		auditOf(c).note("%s %s", allowlisted(args.Jail), allowlisted(addr.String()))
		ctx, cancel := context.WithTimeout(c.Context(), helperTimeout)
		defer cancel()
		if err := s.h.ChangeFail2ban(ctx, rpc.Fail2banChangeArgs{Jail: args.Jail, IP: addr.String(), Ban: ban}); err != nil {
			return fail2banErr(err)
		}
		return api.OK(c, fiber.Map{})
	}
}

func (s *hostSecurity) firewall(c fiber.Ctx) error {
	return callSecurityStatus(c, "firewall", s.h.SecurityFirewall)
}

func callSecurityStatus[T any](c fiber.Ctx, name string, fn func(context.Context) (T, error)) error {
	ctx, cancel := context.WithTimeout(c.Context(), helperTimeout)
	defer cancel()
	res, err := fn(ctx)
	if err != nil {
		log.Printf("security: %s: %v", name, err)
		return api.Err(fiber.StatusBadGateway, "helper_failed", "could not read the status")
	}
	return api.OK(c, res)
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

func (s *hostSecurity) probeFindings(c fiber.Ctx) error {
	offset, err := strconv.Atoi(c.Query("offset", "0"))
	if err != nil || offset < 0 || offset > 10000 {
		return api.Err(fiber.StatusUnprocessableEntity, "invalid_offset", "invalid findings offset")
	}
	res, err := callHelper(helperTimeout, hostSecurityErr, func(ctx context.Context) (hostsecurity.ProbeMonitorStatus, error) {
		return s.h.ProbeMonitor(ctx, hostsecurity.ProbeMonitorQuery{Offset: offset})
	})
	if err != nil {
		return err
	}
	return api.OK(c, res)
}
