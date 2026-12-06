package server

import (
	"context"
	"errors"
	"regexp"
	"strconv"
	"time"

	"github.com/gofiber/fiber/v3"

	"meow/internal/api"
	coresite "meow/internal/core/stack/site"
	"meow/internal/core/state"
	"meow/internal/helper"
)

// Tools: the panel side of the helper's tools.* actions (`meow` subcommands as
// background jobs). The helper owns the jobs and the output (in memory only);
// this is a thin, validated proxy plus the catalog the UI builds its forms from.
//
// All /tools routes are session-only. Running installer commands as root is
// the most powerful thing the panel does, a bearer token (scoped, long-lived,
// possibly in scripts) should not be able to start one, and job status hands
// out generated credentials once, which only a logged-in person should see.

// toolHelperTimeout bounds one helper call; starting a job and reading its
// status both return immediately.
const toolHelperTimeout = 15 * time.Second

type toolArg struct {
	Name     string             `json:"name"` // the request field: domain | php | db | pma | admin | settings
	Type     string             `json:"type"` // domain | php | bool | wp_admin | php_settings
	Label    string             `json:"label"`
	Help     string             `json:"help,omitempty"`
	Required bool               `json:"required"`
	Options  []string           `json:"options,omitempty"` // php: installed versions
	Fields   []coresite.Setting `json:"fields,omitempty"`  // php_settings: the keys meow accepts
}

type toolDef struct {
	ID          string    `json:"id"`
	Label       string    `json:"label"`
	Description string    `json:"description"`
	Group       string    `json:"group"` // apps | pma | php | maintenance
	Site        string    `json:"site"`  // "" (no domain) | new (creates the site) | existing (needs a panel/installer site)
	Confirm     bool      `json:"confirm"`
	Args        []toolArg `json:"args"`
}

func toolCatalog(e *state.Env) []toolDef {
	vers := make([]string, 0, len(e.PHP))
	for _, p := range e.PHP {
		vers = append(vers, p.Ver)
	}
	php := toolArg{Name: "php", Type: "php", Label: "PHP version", Help: "Default: the installer's first PHP.", Options: vers}
	dom := func(help string) toolArg {
		return toolArg{Name: "domain", Type: "domain", Label: "Domain", Help: help, Required: true}
	}
	pma := toolArg{Name: "pma", Type: "bool", Label: "Enable phpMyAdmin on this site", Help: "Needs phpMyAdmin installed."}
	hasDB := e.DB.Engine != ""
	laravelArgs := []toolArg{dom("A new domain: meow creates its nginx site."), php}
	if hasDB {
		laravelArgs = append(laravelArgs, toolArg{Name: "db", Type: "bool", Label: "Create a database and user"})
	}
	laravelArgs = append(laravelArgs, pma)
	return []toolDef{
		{ID: helper.ToolWPInstall, Label: "Install WordPress", Group: "apps", Site: "new",
			Description: "Creates a new site with a database and wp-cli (meow wp install). The domain must not have a site yet; it is imported into the panel afterwards.",
			Args: []toolArg{dom("A new domain: meow creates its nginx site."), php, pma,
				{Name: "admin", Type: "wp_admin", Label: "Create the admin account now", Help: "Leave the password empty to have one generated and shown once."}}},
		{ID: helper.ToolLaravelNew, Label: "New Laravel project", Group: "apps", Site: "new",
			Description: "Creates a new site with a Laravel project via Composer (meow laravel new). The domain must not have a site yet.",
			Args:        laravelArgs},
		{ID: helper.ToolPMAInstall, Label: "Install phpMyAdmin", Group: "pma",
			Description: "Downloads phpMyAdmin (checksum verified) and creates its /pma login. Attach it to sites afterwards.", Args: []toolArg{}},
		{ID: helper.ToolPMAAttach, Label: "Attach phpMyAdmin to a site", Group: "pma", Site: "existing",
			Description: "Adds /pma to the site's nginx config. A later save of the site in the panel drops it again.",
			Args:        []toolArg{dom("A site that already exists.")}},
		{ID: helper.ToolPMARemove, Label: "Remove phpMyAdmin", Group: "pma", Confirm: true,
			Description: "Removes phpMyAdmin, its /pma login and the include from every site.", Args: []toolArg{}},
		{ID: helper.ToolPHPSet, Label: "Change PHP settings", Group: "php",
			Description: "meow php set: values kept across meow tune. The panel's own PHP page (zz-lemp-panel.ini) loads later and wins for the keys both set.",
			Args: []toolArg{php, {Name: "settings", Type: "php_settings", Label: "Settings", Required: true,
				Help: "Fill in only what you want to change.", Fields: coresite.Settings}}},
		{ID: helper.ToolPHPShow, Label: "Show PHP settings", Group: "php", Description: "meow php show: the effective values.", Args: []toolArg{php}},
		{ID: helper.ToolComposerInstall, Label: "Install Composer", Group: "maintenance",
			Description: "Installs Composer with its installer signature verified (kept if already installed).", Args: []toolArg{}},
		{ID: helper.ToolTuneShow, Label: "Preview tuning", Group: "maintenance",
			Description: "meow tune --show: what the installer would set for this server's RAM and CPUs. Changes nothing.", Args: []toolArg{}},
		{ID: helper.ToolStatus, Label: "Installer status", Group: "maintenance",
			Description: "meow status: versions, sites and what is installed.", Args: []toolArg{}},
		{ID: helper.ToolVerify, Label: "Verify installer files", Group: "maintenance",
			Description: "meow verify: checks the installed meow-lemp files against its manifest.", Args: []toolArg{}},
		{ID: helper.ToolVersions, Label: "Installable versions", Group: "maintenance",
			Description: "meow versions: PHP and database versions with LTS/EOL status.", Args: []toolArg{}},
	}
}

type toolAdminReq struct {
	User     string `json:"user" validate:"required,max=60"`
	Email    string `json:"email" validate:"max=254"`
	Password string `json:"password" validate:"max=128"`
	Title    string `json:"title" validate:"max=100"`
}

// toolRunReq: field rules per tool are the helper's (authoritative); this
// only bounds sizes. Passwords are never logged or audited (the audit log
// stores no bodies).
type toolRunReq struct {
	Domain   string            `json:"domain" validate:"omitempty,domain"`
	PHP      string            `json:"php" validate:"max=8"`
	DB       bool              `json:"db"`
	PMA      bool              `json:"pma"`
	Admin    *toolAdminReq     `json:"admin" validate:"omitempty"`
	Settings map[string]string `json:"settings" validate:"max=32,dive,keys,max=64,endkeys,max=256"`
}

type tools struct {
	h       Helper
	catalog []toolDef
}

func newTools(e *state.Env, h Helper) *tools { return &tools{h: h, catalog: toolCatalog(e)} }

func (t *tools) list(c fiber.Ctx) error { return api.OK(c, t.catalog) }

var toolFieldRe = regexp.MustCompile(`^([A-Za-z_.]{1,64}): (.+)$`)

// toolErr maps helper errors. invalid_args messages from the tools actions are
// "<field>: <fixed reason>" and never contain a value, so they can be shown.
func toolErr(err error) error {
	var he *helper.Error
	if !errors.As(err, &he) {
		return helperErr(err)
	}
	switch he.Code {
	case helper.CodeBusy:
		return api.Err(fiber.StatusConflict, "busy", "another tool is still running; wait for it to finish")
	case helper.CodeNotFound:
		return api.Err(fiber.StatusNotFound, "not_found", "no such job (jobs are forgotten when the helper restarts)")
	case helper.CodeConflict:
		return api.Err(fiber.StatusConflict, "site_exists", "a site for this domain already exists; the installer only creates new sites")
	case helper.CodeInvalidArgs:
		switch he.Message {
		case "domain has no managed vhost":
			return api.Err(fiber.StatusUnprocessableEntity, "no_site", "the domain has no site yet")
		case "tools not configured":
			return api.Err(fiber.StatusServiceUnavailable, "tools_unavailable", "the helper has no installer configured (-meow-bin)")
		}
		if m := toolFieldRe.FindStringSubmatch(he.Message); m != nil {
			return queryErr(m[1], m[2])
		}
	}
	return helperErr(err)
}

func (t *tools) known(id string) bool {
	for _, d := range t.catalog {
		if d.ID == id {
			return true
		}
	}
	return false
}

func (t *tools) run(c fiber.Ctx) error {
	id := c.Params("tool")
	if !t.known(id) {
		return api.Err(fiber.StatusNotFound, "not_found", "unknown tool")
	}
	in, err := api.Bind[toolRunReq](c)
	if err != nil {
		return err
	}
	a := helper.ToolRunArgs{Tool: id, Domain: in.Domain, PHP: in.PHP, DB: in.DB, PMA: in.PMA, Settings: in.Settings}
	if in.Admin != nil {
		a.Admin = &helper.WPAdmin{User: in.Admin.User, Email: in.Admin.Email, Password: in.Admin.Password, Title: in.Admin.Title}
	}
	ctx, cancel := context.WithTimeout(context.Background(), toolHelperTimeout)
	defer cancel()
	var res helper.ToolRunResult
	if err := t.h.Call(ctx, helper.ActionToolsRun, a, &res); err != nil {
		return toolErr(err)
	}
	auditActor(c, nil, "tool "+id) // a catalog id, never user input
	return c.Status(fiber.StatusAccepted).JSON(api.Envelope{Data: fiber.Map{"job": res.Job, "tool": id}})
}

func (t *tools) jobs(c fiber.Ctx) error {
	ctx, cancel := context.WithTimeout(context.Background(), toolHelperTimeout)
	defer cancel()
	var res helper.ToolListResult
	if err := t.h.Call(ctx, helper.ActionToolsList, struct{}{}, &res); err != nil {
		return toolErr(err)
	}
	return api.OK(c, res.Jobs)
}

var jobIDRe = regexp.MustCompile(`^[0-9a-f]{16}$`)

// job returns the status and the output from ?offset= (default 0). When the
// job has ended successfully the first call also carries `secrets` (database
// or login passwords meow generated); the helper forgets them after that.
func (t *tools) job(c fiber.Ctx) error {
	id := c.Params("id")
	if !jobIDRe.MatchString(id) {
		return api.Err(fiber.StatusNotFound, "not_found", "no such job")
	}
	var off int64
	if v := c.Query("offset"); v != "" {
		var err error
		if off, err = strconv.ParseInt(v, 10, 64); err != nil || off < 0 {
			return queryErr("offset", "must be a non-negative integer")
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), toolHelperTimeout)
	defer cancel()
	var res helper.ToolStatusResult
	if err := t.h.Call(ctx, helper.ActionToolsStatus, helper.ToolStatusArgs{Job: id, Offset: off}, &res); err != nil {
		return toolErr(err)
	}
	return api.OK(c, res)
}
