package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/gofiber/fiber/v3"

	"meow/internal/panel/api"
	"meow/internal/panel/helper"
)

type phpVersion struct {
	Version    string         `json:"version"`
	FPMService string         `json:"fpm_service"`
	Ini        map[string]int `json:"ini"` // panel overrides; unset keys keep the installer defaults
}

type iniReq struct {
	Ini map[string]int `json:"ini"`
}

// phpInfo is GET /php: installed versions with their overrides, plus the
// bounds the UI needs for ini keys and per-site pool tuning.
func (s *sites) phpInfo(c fiber.Ctx) error {
	vers := make([]phpVersion, 0, len(s.env.PHP))
	for _, p := range s.env.PHP {
		v, err := s.phpVersion(p.Ver)
		if err != nil {
			return err
		}
		vers = append(vers, *v)
	}
	return api.OK(c, fiber.Map{
		"versions":   vers,
		"ini_limits": helper.IniLimits,
		"pool_limits": fiber.Map{
			"pm":           helper.PMs,
			"max_children": helper.IniLimit{Min: helper.MinChildren, Max: helper.MaxChildren},
		},
	})
}

func (s *sites) phpVersion(ver string) (*phpVersion, error) {
	for _, p := range s.env.PHP {
		if p.Ver != ver {
			continue
		}
		v := &phpVersion{Version: p.Ver, FPMService: p.FPMService, Ini: map[string]int{}}
		var ini string
		err := s.db.QueryRow(`SELECT ini FROM php_settings WHERE version = ?`, ver).Scan(&ini)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		json.Unmarshal([]byte(ini), &v.Ini)
		return v, nil
	}
	return nil, api.Err(fiber.StatusNotFound, "not_found", "php version not installed")
}

// putIni replaces the per-version php.ini overrides (empty map removes them).
func (s *sites) putIni(c fiber.Ctx) error {
	ver := c.Params("version")
	if _, err := s.phpVersion(ver); err != nil {
		return err
	}
	in, err := api.Bind[iniReq](c)
	if err != nil {
		return err
	}
	if k, m := helper.CheckIni(in.Ini); k != "" {
		return &api.Error{Status: fiber.StatusUnprocessableEntity, Code: "validation_failed", Message: "validation failed",
			Fields: []api.FieldError{{Field: "ini." + k, Message: m}}}
	}
	if in.Ini == nil {
		in.Ini = map[string]int{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), helperTimeout)
	defer cancel()
	if err := s.h.Call(ctx, helper.ActionPHPWriteIni, helper.IniArgs{PHP: ver, Ini: in.Ini}, nil); err != nil {
		return helperErr(err)
	}
	b, _ := json.Marshal(in.Ini)
	if _, err := s.db.Exec(`INSERT INTO php_settings (version, ini, updated_at) VALUES (?, ?, ?)
		ON CONFLICT(version) DO UPDATE SET ini = excluded.ini, updated_at = excluded.updated_at`, ver, string(b), time.Now().Unix()); err != nil {
		return err
	}
	v, err := s.phpVersion(ver)
	if err != nil {
		return err
	}
	return api.OK(c, v)
}
