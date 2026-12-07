package server

import (
	"github.com/gofiber/fiber/v3"

	"meow/internal/panel/api"
	"meow/internal/panel/sysinfo"
)

func metrics(col *sysinfo.Collector) fiber.Handler {
	return func(c fiber.Ctx) error { return api.OK(c, col.Collect()) }
}
