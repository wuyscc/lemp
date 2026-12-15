package server

import (
	"bytes"
	"context"
	"encoding/json"
	"io"

	"github.com/gofiber/fiber/v3"

	"meow/internal/core/stack/db"
	"meow/internal/panel/api"
)

func (d *dbs) logging(c fiber.Ctx) error {
	if err := dbRegistryErr(d.registry.requireEngine()); err != nil {
		return err
	}
	info, err := callHelper(toolHelperTimeout, nil, d.registry.h.DBLogging)
	if err != nil {
		return err
	}
	return api.OK(c, info)
}

func (d *dbs) setLogging(c fiber.Ctx) error {
	var change db.LoggingUpdate
	decoder := json.NewDecoder(bytes.NewReader(c.Body()))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&change); err != nil || decoder.Decode(new(any)) != io.EOF {
		return api.Err(fiber.StatusBadRequest, "bad_json", "send a JSON object with supported logging settings")
	}
	if err := change.Validate(); err != nil {
		return &api.Error{Status: fiber.StatusUnprocessableEntity, Code: "validation_failed", Message: err.Error()}
	}
	if err := dbRegistryErr(d.registry.requireEngine()); err != nil {
		return err
	}
	info, err := callHelper(helperTimeout, nil, func(ctx context.Context) (db.Logging, error) {
		return d.registry.h.SetDBLogging(ctx, change)
	})
	if err != nil {
		return err
	}
	auditOf(c).note("updated database logging")
	return api.OK(c, info)
}
