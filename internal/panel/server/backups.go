package server

import (
	"context"
	"strconv"

	"github.com/gofiber/fiber/v3"

	"meow/internal/panel/api"
	"meow/internal/panel/backups"
)

type backupHandler struct {
	bk *backups.Backups
}

func toBackupQuery(q api.ListQuery) backups.ListQuery {
	return backups.ListQuery{
		Q:         q.Q,
		Filter:    q.Filter,
		SortField: q.Sort.Field,
		SortDesc:  q.Sort.Desc,
		PerPage:   q.PerPage,
		Offset:    q.Offset(),
	}
}

func idParam(c fiber.Ctx, what string) (int64, error) {
	n, err := strconv.ParseInt(c.Params("id"), 10, 64)
	if err != nil {
		return 0, api.Err(fiber.StatusNotFound, "not_found", what+" not found")
	}
	return n, nil
}

func (h *backupHandler) listJobs(c fiber.Ctx) error {
	q, err := api.ParseList(c, backups.JobSort, backups.JobFilter, "domain")
	if err != nil {
		return err
	}
	jobs, total, err := h.bk.ListJobs(toBackupQuery(q))
	if err != nil {
		return mapDomainErr(err)
	}
	return api.List(c, jobs, q, total)
}

func (h *backupHandler) createJob(c fiber.Ctx) error {
	in, err := api.Bind[backups.JobInput](c)
	if err != nil {
		return err
	}
	j, err := h.bk.CreateJob(in)
	if err != nil {
		return mapDomainErr(err)
	}
	return c.Status(fiber.StatusCreated).JSON(api.Envelope{Data: j})
}

func (h *backupHandler) updateJob(c fiber.Ctx) error {
	id, err := idParam(c, "backup job")
	if err != nil {
		return err
	}
	in, err := api.Bind[backups.JobInput](c)
	if err != nil {
		return err
	}
	j, err := h.bk.UpdateJob(id, in)
	if err != nil {
		return mapDomainErr(err)
	}
	return api.OK(c, j)
}

func (h *backupHandler) deleteJob(c fiber.Ctx) error {
	id, err := idParam(c, "backup job")
	if err != nil {
		return err
	}
	if err := h.bk.DeleteJob(id); err != nil {
		return mapDomainErr(err)
	}
	return api.OK(c, fiber.Map{})
}

func (h *backupHandler) runJob(c fiber.Ctx) error {
	id, err := idParam(c, "backup job")
	if err != nil {
		return err
	}
	r, err := h.bk.RunJob(id)
	if err != nil {
		return mapDomainErr(err)
	}
	return c.Status(fiber.StatusAccepted).JSON(api.Envelope{Data: r})
}

func (h *backupHandler) listRuns(c fiber.Ctx) error {
	q, err := api.ParseList(c, backups.RunSort, backups.RunFilter, "-started_at")
	if err != nil {
		return err
	}
	out, total, err := h.bk.ListRuns(toBackupQuery(q))
	if err != nil {
		return mapDomainErr(err)
	}
	return api.List(c, out, q, total)
}

func (h *backupHandler) restore(c fiber.Ctx) error {
	id, err := idParam(c, "backup run")
	if err != nil {
		return err
	}
	in, err := api.Bind[backups.RestoreInput](c)
	if err != nil {
		return err
	}
	r, err := h.bk.RestoreRun(id, in)
	if err != nil {
		return mapDomainErr(err)
	}
	return c.Status(fiber.StatusAccepted).JSON(api.Envelope{Data: r})
}

func (h *backupHandler) deleteRun(c fiber.Ctx) error {
	id, err := idParam(c, "backup run")
	if err != nil {
		return err
	}
	if err := h.bk.DeleteRun(context.Background(), id); err != nil {
		return mapDomainErr(err)
	}
	return api.OK(c, fiber.Map{})
}

func (h *backupHandler) listTargets(c fiber.Ctx) error {
	q, err := api.ParseList(c, backups.TargetSort, nil, "name")
	if err != nil {
		return err
	}
	out, total, err := h.bk.ListTargets(toBackupQuery(q))
	if err != nil {
		return mapDomainErr(err)
	}
	return api.List(c, out, q, total)
}

func (h *backupHandler) createTarget(c fiber.Ctx) error {
	in, err := api.Bind[backups.TargetInput](c)
	if err != nil {
		return err
	}
	out, err := h.bk.CreateTarget(in)
	if err != nil {
		return mapDomainErr(err)
	}
	return c.Status(fiber.StatusCreated).JSON(api.Envelope{Data: out})
}

func (h *backupHandler) updateTarget(c fiber.Ctx) error {
	id, err := idParam(c, "backup target")
	if err != nil {
		return err
	}
	in, err := api.Bind[backups.TargetInput](c)
	if err != nil {
		return err
	}
	out, err := h.bk.UpdateTarget(id, in)
	if err != nil {
		return mapDomainErr(err)
	}
	return api.OK(c, out)
}

func (h *backupHandler) deleteTarget(c fiber.Ctx) error {
	id, err := idParam(c, "backup target")
	if err != nil {
		return err
	}
	if err := h.bk.DeleteTarget(id); err != nil {
		return mapDomainErr(err)
	}
	return api.OK(c, fiber.Map{})
}

func (h *backupHandler) testTarget(c fiber.Ctx) error {
	in, err := api.Bind[backups.TargetTestInput](c)
	if err != nil {
		return err
	}
	res, err := h.bk.TestTarget(context.Background(), in)
	if err != nil {
		return mapDomainErr(err)
	}
	return api.OK(c, res)
}
