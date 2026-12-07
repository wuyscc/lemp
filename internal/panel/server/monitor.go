package server

import (
	"github.com/gofiber/fiber/v3"

	"meow/internal/panel/api"
	"meow/internal/panel/monitoring"
)

type monitorHandler struct {
	mon *monitoring.Monitor
	ntf *monitoring.Notifier
}

func (h *monitorHandler) getSettings(c fiber.Ctx) error {
	return api.OK(c, h.mon.Settings())
}

func (h *monitorHandler) putSettings(c fiber.Ctx) error {
	in, err := api.Bind[monitoring.Settings](c)
	if err != nil {
		return err
	}
	out, err := h.mon.UpdateSettings(in)
	if err != nil {
		return err
	}
	return api.OK(c, out)
}

func (h *monitorHandler) status(c fiber.Ctx) error {
	resp, err := h.mon.Status()
	if err != nil {
		return err
	}
	if h.ntf != nil {
		if n, err := h.ntf.EnabledCount(); err == nil {
			resp.Channels = n
		}
	}
	return api.OK(c, resp)
}
