package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/gofiber/fiber/v3"

	"meow/internal/core/stack/php"
	"meow/internal/core/state"
	"meow/internal/panel/api"
	"meow/internal/panel/helper/rpc"
)

type phpVersion struct {
	CurrentIni map[string]string `json:"current_ini,omitempty"`
	Version    string            `json:"version"`
	FPMService string            `json:"fpm_service"`
	Active     bool              `json:"active"`
	Default    bool              `json:"default"`
	Ini        map[string]int    `json:"ini"` // panel overrides; unset keys keep the installer defaults
}

type iniReq struct {
	Ini map[string]int `json:"ini"`
}

func livePHPs(ctx context.Context, env *state.Env, h *rpc.Client) ([]rpc.PHPVersionInfo, []string) {
	if h != nil {
		if res, err := h.PHPList(ctx); err == nil && (res.Versions != nil || res.Available != nil) {
			return res.Versions, res.Available
		}
	}
	vers := make([]rpc.PHPVersionInfo, 0, len(env.PHP))
	for i, p := range env.PHP {
		vers = append(vers, rpc.PHPVersionInfo{
			Version:    p.Ver,
			FPMService: p.FPMService,
			Default:    i == 0,
		})
	}
	return vers, []string{}
}

func (s *sites) currentPHPs(ctx context.Context) ([]rpc.PHPVersionInfo, []string) {
	return livePHPs(ctx, s.env, s.h)
}

// phpInfo is GET /php: installed versions with their overrides, plus the
// bounds the UI needs for ini keys and per-site pool tuning.
func (s *sites) phpInfo(c fiber.Ctx) error {
	ctx, cancel := context.WithTimeout(context.Background(), helperTimeout)
	defer cancel()
	list, avail := s.currentPHPs(ctx)
	vers := make([]phpVersion, 0, len(list))
	for _, p := range list {
		v, err := s.phpVersionWith(p.Version, p.FPMService, p.Active, p.Default)
		if err != nil {
			return err
		}
		v.CurrentIni = p.CurrentIni
		vers = append(vers, *v)
	}
	return api.OK(c, fiber.Map{
		"versions":           vers,
		"available_versions": avail,
		"ini_limits":         rpc.IniLimits,
		"pool_limits": fiber.Map{
			"pm":           rpc.PMs,
			"max_children": rpc.IniLimit{Min: rpc.MinChildren, Max: rpc.MaxChildren},
		},
	})
}

func (s *sites) phpVersionWith(ver, fpmService string, active, def bool) (*phpVersion, error) {
	v := &phpVersion{Version: ver, FPMService: fpmService, Active: active, Default: def, Ini: map[string]int{}}
	var ini string
	err := s.db.QueryRow(`SELECT ini FROM php_settings WHERE version = ?`, ver).Scan(&ini)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	json.Unmarshal([]byte(ini), &v.Ini)
	return v, nil
}

func (s *sites) phpVersion(ver string) (*phpVersion, error) {
	ctx, cancel := context.WithTimeout(context.Background(), helperTimeout)
	defer cancel()
	list, _ := s.currentPHPs(ctx)
	for _, p := range list {
		if p.Version == ver {
			return s.phpVersionWith(p.Version, p.FPMService, p.Active, p.Default)
		}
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
	if k, m := rpc.CheckIni(in.Ini); k != "" {
		return &api.Error{Status: fiber.StatusUnprocessableEntity, Code: "validation_failed", Message: "validation failed",
			Fields: []api.FieldError{{Field: "ini." + k, Message: m}}}
	}
	if in.Ini == nil {
		in.Ini = map[string]int{}
	}
	defer s.records.lock()()
	if err := callHelperVoid(helperTimeout, nil, func(ctx context.Context) error {
		return s.h.WriteIni(ctx, rpc.IniArgs{PHP: ver, Ini: in.Ini})
	}); err != nil {
		return err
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

type extReq struct {
	Extensions []string `json:"extensions" validate:"required,min=1,max=50,dive,php_ext"`
}

func (s *sites) listExt(c fiber.Ctx) error {
	ver := c.Params("version")
	if _, err := s.phpVersion(ver); err != nil {
		return err
	}
	res, err := callHelper(helperTimeout, nil, func(ctx context.Context) (rpc.PHPExtListResult, error) {
		return s.h.PHPExtList(ctx, ver)
	})
	if err != nil {
		return err
	}
	return api.OK(c, res)
}

func (s *sites) addExt(c fiber.Ctx) error {
	ver := c.Params("version")
	if _, err := s.phpVersion(ver); err != nil {
		return err
	}
	in, err := api.Bind[extReq](c)
	if err != nil {
		return err
	}
	res, err := callHelper(toolHelperTimeout, asyncJobErr, func(ctx context.Context) (rpc.ToolRunResult, error) {
		return s.h.PHPExtAdd(ctx, rpc.PHPExtArgs{PHP: ver, Extensions: in.Extensions})
	})
	if err != nil {
		return err
	}
	return c.Status(fiber.StatusAccepted).JSON(api.Envelope{Data: fiber.Map{"job": res.Job, "extensions": in.Extensions}})
}

func (s *sites) deleteExt(c fiber.Ctx) error {
	ver := c.Params("version")
	if _, err := s.phpVersion(ver); err != nil {
		return err
	}
	ext := c.Params("ext")
	if !rpc.ValidPHPExt(ext) {
		return &api.Error{Status: fiber.StatusUnprocessableEntity, Code: "validation_failed", Message: "validation failed",
			Fields: []api.FieldError{{Field: "ext", Message: "must be 1-64 lowercase letters, digits, '_' or '-' starting with a letter or digit"}}}
	}
	res, err := callHelper(toolHelperTimeout, asyncJobErr, func(ctx context.Context) (rpc.ToolRunResult, error) {
		return s.h.PHPExtRemove(ctx, rpc.PHPExtArgs{PHP: ver, Extensions: []string{ext}})
	})
	if err != nil {
		return err
	}
	return c.Status(fiber.StatusAccepted).JSON(api.Envelope{Data: fiber.Map{"job": res.Job}})
}

func (s *sites) phpLegacy(c fiber.Ctx) error {
	if s.h == nil {
		return api.Err(fiber.StatusBadGateway, "helper_unavailable", "the privileged helper is unavailable")
	}
	res, err := callHelper(helperTimeout, func(err error) error {
		_ = helperErr(err) // record helper diagnostics without returning them to the browser
		return api.Err(fiber.StatusBadGateway, "php_legacy_unverified", "could not verify legacy PHP packages for this host; check repository connectivity and retry")
	}, s.h.PHPLegacy)
	if err != nil {
		return err
	}
	return api.OK(c, res)
}

type phpInstallReq struct {
	Version  string `json:"version" validate:"required,max=8"`
	AllowEOL bool   `json:"allow_eol"`
}

func (s *sites) installPHP(c fiber.Ctx) error {
	in, err := api.Bind[phpInstallReq](c)
	if err != nil {
		return err
	}
	if !php.ValidVersion(in.Version) {
		return api.FieldErr("version", "expected a PHP version like 8.3")
	}
	res, err := callHelper(toolHelperTimeout, func(err error) error {
		var he *rpc.Error
		if errors.As(err, &he) && he.Code == rpc.CodeConflict {
			return api.Err(fiber.StatusConflict, "already_installed", he.Message)
		}
		return asyncJobErr(err)
	}, func(ctx context.Context) (rpc.ToolRunResult, error) {
		return s.h.PHPInstall(ctx, rpc.PHPInstallArgs{PHP: in.Version, AllowEOL: in.AllowEOL})
	})
	if err != nil {
		return err
	}
	auditOf(c).note("php install %s", allowlisted(in.Version)) // php.ValidVersion
	return c.Status(fiber.StatusAccepted).JSON(api.Envelope{Data: fiber.Map{"job": res.Job, "version": in.Version}})
}

func (s *sites) removePHP(c fiber.Ctx) error {
	ver := c.Params("version")
	if _, err := s.phpVersion(ver); err != nil {
		return err
	}
	force := c.Query("force") == "true" || c.Query("force") == "1"
	res, err := callHelper(toolHelperTimeout, asyncJobErr, func(ctx context.Context) (rpc.ToolRunResult, error) {
		return s.h.PHPRemove(ctx, ver, force)
	})
	if err != nil {
		return err
	}
	auditOf(c).note("php remove %s", allowlisted(ver)) // an installed version
	return c.Status(fiber.StatusAccepted).JSON(api.Envelope{Data: fiber.Map{"job": res.Job, "version": ver}})
}

func (s *sites) setDefaultPHP(c fiber.Ctx) error {
	ver := c.Params("version")
	if _, err := s.phpVersion(ver); err != nil {
		return err
	}
	if err := callHelperVoid(helperTimeout, nil, func(ctx context.Context) error {
		return s.h.PHPDefault(ctx, ver)
	}); err != nil {
		return err
	}
	auditOf(c).note("php default %s", allowlisted(ver)) // an installed version
	return api.OK(c, fiber.Map{"version": ver})
}
