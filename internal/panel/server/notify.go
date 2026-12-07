package server

import (
	"github.com/gofiber/fiber/v3"

	"meow/internal/panel/api"
	"meow/internal/panel/monitoring"
)

type notifyHandler struct {
	ntf *monitoring.Notifier
}

func (h *notifyHandler) listChannels(c fiber.Ctx) error {
	list, err := h.ntf.ListChannels()
	if err != nil {
		return mapDomainErr(err)
	}
	return api.OK(c, list)
}

func (h *notifyHandler) createChannel(c fiber.Ctx) error {
	in, err := api.Bind[monitoring.ChannelInput](c)
	if err != nil {
		return err
	}
	out, err := h.ntf.CreateChannel(in)
	if err != nil {
		return mapDomainErr(err)
	}
	return c.Status(fiber.StatusCreated).JSON(api.Envelope{Data: out})
}

func (h *notifyHandler) updateChannel(c fiber.Ctx) error {
	id, err := idParam(c, "channel")
	if err != nil {
		return err
	}
	in, err := api.Bind[monitoring.ChannelInput](c)
	if err != nil {
		return err
	}
	out, err := h.ntf.UpdateChannel(id, in)
	if err != nil {
		return mapDomainErr(err)
	}
	return api.OK(c, out)
}

func (h *notifyHandler) deleteChannel(c fiber.Ctx) error {
	id, err := idParam(c, "channel")
	if err != nil {
		return err
	}
	if err := h.ntf.DeleteChannel(id); err != nil {
		return mapDomainErr(err)
	}
	return api.OK(c, fiber.Map{})
}

func (h *notifyHandler) testChannel(c fiber.Ctx) error {
	id, err := idParam(c, "channel")
	if err != nil {
		return err
	}
	res, err := h.ntf.TestChannel(c.Context(), id)
	if err != nil {
		return mapDomainErr(err)
	}
	return api.OK(c, res)
}
