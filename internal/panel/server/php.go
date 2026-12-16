package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"sync"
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

// phpRuntime owns the live PHP catalog, per-version php.ini overrides
// (php_settings), and the /php/* HTTP handlers.
type phpRuntime struct {
	db  *sql.DB
	env *state.Env
	h   *rpc.Client
	mu  sync.Mutex // serializes php.ini writes and php_settings updates
}

func newPHPRuntime(db *sql.DB, env *state.Env, h *rpc.Client) *phpRuntime {
	return &phpRuntime{db: db, env: env, h: h}
}

func (p *phpRuntime) catalog(ctx context.Context) ([]rpc.PHPVersionInfo, []string) {
	return p.readVersions(ctx, rpc.PHPListArgs{})
}

func (p *phpRuntime) readVersions(ctx context.Context, scope rpc.PHPListArgs) ([]rpc.PHPVersionInfo, []string) {
	if p.h != nil {
		res, err := p.h.PHPListScoped(ctx, scope)
		if err == nil && (res.Versions != nil || res.Available != nil) {
			return res.Versions, res.Available
		}
	}
	vers := make([]rpc.PHPVersionInfo, 0, len(p.env.PHP))
	for i, v := range p.env.PHP {
		vers = append(vers, rpc.PHPVersionInfo{
			Version:    v.Ver,
			FPMService: v.FPMService,
			Default:    i == 0,
		})
	}
	return vers, []string{}
}

func (p *phpRuntime) versions(ctx context.Context) []string {
	phps, _ := p.readVersions(ctx, rpc.PHPListArgs{InventoryOnly: true})
	vers := make([]string, 0, len(phps))
	for _, v := range phps {
		vers = append(vers, v.Version)
	}
	return vers
}

// hasVersion reports whether ver is currently installed without querying php_settings.
func (p *phpRuntime) hasVersion(ver string) bool {
	return p.hasVersionCtx(context.Background(), ver)
}

func (p *phpRuntime) hasVersionCtx(ctx context.Context, ver string) bool {
	hctx, cancel := context.WithTimeout(ctx, helperTimeout)
	defer cancel()
	vers, _ := p.readVersions(hctx, rpc.PHPListArgs{InventoryOnly: true})
	for _, v := range vers {
		if v.Version == ver {
			return true
		}
	}
	return false
}

func (p *phpRuntime) requireVersion(ver string) error {
	return p.requireVersionCtx(context.Background(), ver)
}

func (p *phpRuntime) requireVersionCtx(ctx context.Context, ver string) error {
	if !p.hasVersionCtx(ctx, ver) {
		return api.Err(fiber.StatusNotFound, "not_found", "php version not installed")
	}
	return nil
}

func (p *phpRuntime) phpBin(ver string) string {
	if ver == "" {
		ctx, cancel := context.WithTimeout(context.Background(), helperTimeout)
		defer cancel()
		vers, _ := p.readVersions(ctx, rpc.PHPListArgs{InventoryOnly: true})
		for _, v := range vers {
			if v.Default {
				ver = v.Version
				break
			}
		}
		if ver == "" && len(vers) > 0 {
			ver = vers[0].Version
		}
	}
	return rpc.PHPBin(p.env.Family, ver)
}

// info is GET /php: installed versions with their overrides, plus the
// bounds the UI needs for ini keys and per-site pool tuning.
func (p *phpRuntime) info(c fiber.Ctx) error {
	ctx, cancel := context.WithTimeout(c.Context(), helperTimeout)
	defer cancel()
	list, avail := p.catalog(ctx)
	vers := make([]phpVersion, 0, len(list))
	for _, item := range list {
		v, err := p.versionWith(item.Version, item.FPMService, item.Active, item.Default)
		if err != nil {
			return err
		}
		v.CurrentIni = item.CurrentIni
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

func (p *phpRuntime) versionWith(ver, fpmService string, active, def bool) (*phpVersion, error) {
	v := &phpVersion{Version: ver, FPMService: fpmService, Active: active, Default: def, Ini: map[string]int{}}
	var ini string
	err := p.db.QueryRow(`SELECT ini FROM php_settings WHERE version = ?`, ver).Scan(&ini)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	json.Unmarshal([]byte(ini), &v.Ini)
	return v, nil
}

func (p *phpRuntime) version(ctx context.Context, ver string) (*phpVersion, error) {
	hctx, cancel := context.WithTimeout(ctx, helperTimeout)
	defer cancel()
	list, _ := p.readVersions(hctx, rpc.PHPListArgs{Version: ver})
	for _, item := range list {
		if item.Version == ver {
			v, err := p.versionWith(item.Version, item.FPMService, item.Active, item.Default)
			if err != nil {
				return nil, err
			}
			v.CurrentIni = item.CurrentIni
			return v, nil
		}
	}
	return nil, api.Err(fiber.StatusNotFound, "not_found", "php version not installed")
}

// putIni replaces the per-version php.ini overrides (empty map removes them).
func (p *phpRuntime) putIni(c fiber.Ctx) error {
	ver := c.Params("version")
	if err := p.requireVersionCtx(c.Context(), ver); err != nil {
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
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := callHelperVoid(helperTimeout, nil, func(ctx context.Context) error {
		return p.h.WriteIni(ctx, rpc.IniArgs{PHP: ver, Ini: in.Ini})
	}); err != nil {
		return err
	}
	b, _ := json.Marshal(in.Ini)
	if _, err := p.db.Exec(`INSERT INTO php_settings (version, ini, updated_at) VALUES (?, ?, ?)
		ON CONFLICT(version) DO UPDATE SET ini = excluded.ini, updated_at = excluded.updated_at`, ver, string(b), time.Now().Unix()); err != nil {
		return err
	}
	v, err := p.version(c.Context(), ver)
	if err != nil {
		return err
	}
	return api.OK(c, v)
}

type extReq struct {
	Extensions []string `json:"extensions" validate:"required,min=1,max=50,dive,php_ext"`
}

func (p *phpRuntime) listExt(c fiber.Ctx) error {
	ver := c.Params("version")
	if err := p.requireVersionCtx(c.Context(), ver); err != nil {
		return err
	}
	res, err := callHelper(helperTimeout, nil, func(ctx context.Context) (rpc.PHPExtListResult, error) {
		return p.h.PHPExtList(ctx, ver)
	})
	if err != nil {
		return err
	}
	return api.OK(c, res)
}

func (p *phpRuntime) addExt(c fiber.Ctx) error {
	ver := c.Params("version")
	if err := p.requireVersionCtx(c.Context(), ver); err != nil {
		return err
	}
	in, err := api.Bind[extReq](c)
	if err != nil {
		return err
	}
	res, err := callHelper(toolHelperTimeout, asyncJobErr, func(ctx context.Context) (rpc.ToolRunResult, error) {
		return p.h.PHPExtAdd(ctx, rpc.PHPExtArgs{PHP: ver, Extensions: in.Extensions})
	})
	if err != nil {
		return err
	}
	return c.Status(fiber.StatusAccepted).JSON(api.Envelope{Data: fiber.Map{"job": res.Job, "extensions": in.Extensions}})
}

func (p *phpRuntime) deleteExt(c fiber.Ctx) error {
	ver := c.Params("version")
	if err := p.requireVersionCtx(c.Context(), ver); err != nil {
		return err
	}
	ext := c.Params("ext")
	if !rpc.ValidPHPExt(ext) {
		return &api.Error{Status: fiber.StatusUnprocessableEntity, Code: "validation_failed", Message: "validation failed",
			Fields: []api.FieldError{{Field: "ext", Message: "must be 1-64 lowercase letters, digits, '_' or '-' starting with a letter or digit"}}}
	}
	res, err := callHelper(toolHelperTimeout, asyncJobErr, func(ctx context.Context) (rpc.ToolRunResult, error) {
		return p.h.PHPExtRemove(ctx, rpc.PHPExtArgs{PHP: ver, Extensions: []string{ext}})
	})
	if err != nil {
		return err
	}
	return c.Status(fiber.StatusAccepted).JSON(api.Envelope{Data: fiber.Map{"job": res.Job}})
}

func (p *phpRuntime) legacy(c fiber.Ctx) error {
	res, err := callHelper(helperTimeout, func(err error) error {
		if errors.Is(err, rpc.ErrUnavailable) {
			return helperErr(err)
		}
		_ = helperErr(err) // record helper diagnostics without returning them to the browser
		return api.Err(fiber.StatusBadGateway, "php_legacy_unverified", "could not verify legacy PHP packages for this host; check repository connectivity and retry")
	}, p.h.PHPLegacy)
	if err != nil {
		return err
	}
	return api.OK(c, res)
}

type phpInstallReq struct {
	Version  string `json:"version" validate:"required,max=8"`
	AllowEOL bool   `json:"allow_eol"`
}

func (p *phpRuntime) install(c fiber.Ctx) error {
	in, err := api.Bind[phpInstallReq](c)
	if err != nil {
		return err
	}
	if !php.ValidVersion(in.Version) {
		return api.FieldErr("version", "expected a PHP version like 8.3")
	}
	res, err := callHelper(toolHelperTimeout, phpInstallErr, func(ctx context.Context) (rpc.ToolRunResult, error) {
		return p.h.PHPInstall(ctx, rpc.PHPInstallArgs{PHP: in.Version, AllowEOL: in.AllowEOL})
	})
	if err != nil {
		return err
	}
	auditOf(c).note("php install %s", allowlisted(in.Version)) // php.ValidVersion
	return c.Status(fiber.StatusAccepted).JSON(api.Envelope{Data: fiber.Map{"job": res.Job, "version": in.Version}})
}

func (p *phpRuntime) remove(c fiber.Ctx) error {
	ver := c.Params("version")
	if err := p.requireVersionCtx(c.Context(), ver); err != nil {
		return err
	}
	force := c.Query("force") == "true" || c.Query("force") == "1"
	res, err := callHelper(toolHelperTimeout, asyncJobErr, func(ctx context.Context) (rpc.ToolRunResult, error) {
		return p.h.PHPRemove(ctx, ver, force)
	})
	if err != nil {
		return err
	}
	auditOf(c).note("php remove %s", allowlisted(ver)) // an installed version
	return c.Status(fiber.StatusAccepted).JSON(api.Envelope{Data: fiber.Map{"job": res.Job, "version": ver}})
}

func (p *phpRuntime) setDefault(c fiber.Ctx) error {
	ver := c.Params("version")
	if err := p.requireVersionCtx(c.Context(), ver); err != nil {
		return err
	}
	if err := callHelperVoid(helperTimeout, nil, func(ctx context.Context) error {
		return p.h.PHPDefault(ctx, ver)
	}); err != nil {
		return err
	}
	auditOf(c).note("php default %s", allowlisted(ver)) // an installed version
	return api.OK(c, fiber.Map{"version": ver})
}
