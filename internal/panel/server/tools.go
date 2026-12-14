package server

import (
	"context"
	"strconv"

	"github.com/gofiber/fiber/v3"

	coresite "meow/internal/core/stack/site"
	"meow/internal/core/state"
	"meow/internal/panel/api"
	"meow/internal/panel/helper/rpc"
)

// Tools: the panel side of the helper's tools.* actions (`meow` subcommands as
// background jobs). The helper owns the jobs and the output (in memory only);
// this is a thin, validated proxy plus the catalog the UI builds its forms from.
//
// All /tools routes are session-only. Running installer commands as root is
// the most powerful thing the panel does, a bearer token (scoped, long-lived,
// possibly in scripts) should not be able to start one, and job status hands
// out generated credentials once, which only a logged-in person should see.

type toolArg struct {
	Name     string             `json:"name"` // the request field
	Type     string             `json:"type"` // domain | php | bool | text | wp_admin | php_settings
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

type toolMeta struct {
	Label       string
	Description string
	Group       string // apps | pma | php | maintenance
	Confirm     bool
	DomainHelp  string
}

var toolCatalogMeta = map[string]toolMeta{
	rpc.ToolWPInstall: {
		Label: "Install WordPress", Group: "apps", DomainHelp: "A new domain: meow creates its nginx site.",
		Description: "Creates a panel-managed WordPress site with a database and wp-cli. Use a domain without an existing site.",
	},
	rpc.ToolLaravelNew: {
		Label: "New Laravel project", Group: "apps", DomainHelp: "A new domain: meow creates its nginx site.",
		Description: "Creates a new site with a Laravel project via Composer (meow laravel new). The domain must not have a site yet.",
	},
	rpc.ToolPMAInstall: {
		Label: "Install phpMyAdmin", Group: "pma", DomainHelp: "A new domain for phpMyAdmin.",
		Description: "Downloads phpMyAdmin (checksum verified) and serves it on its own domain behind basic auth.",
	},
	rpc.ToolPMARemove: {
		Label: "Remove phpMyAdmin", Group: "pma", Confirm: true,
		Description: "Removes phpMyAdmin, its vhost, pool, user, and basic-auth login.",
	},
	rpc.ToolPHPSet: {
		Label: "Change PHP settings", Group: "php",
		Description: "meow php set: values kept across meow tune. The panel's own PHP page (zz-meow-panel.ini) loads later and wins for the keys both set.",
	},
	rpc.ToolPHPShow: {
		Label: "Show PHP settings", Group: "php",
		Description: "meow php show: the effective values.",
	},
	rpc.ToolComposerInstall: {
		Label: "Install Composer", Group: "maintenance",
		Description: "Installs Composer with its installer signature verified (kept if already installed).",
	},
	rpc.ToolTuneShow: {
		Label: "Preview tuning", Group: "maintenance",
		Description: "meow tune --show: what the installer would set for this server's RAM and CPUs. Changes nothing.",
	},
	rpc.ToolStatus: {
		Label: "Installer status", Group: "maintenance",
		Description: "meow status: versions, sites and what is installed.",
	},
	rpc.ToolVerify: {
		Label: "Verify installer files", Group: "maintenance",
		Description: "meow verify: checks the installed meow-lemp files against its manifest.",
	},
	rpc.ToolVersions: {
		Label: "Installable versions", Group: "maintenance",
		Description: "meow versions: PHP and database versions with LTS/EOL status.",
	},
}

func toolCatalog(ctx context.Context, e *state.Env, phpRT *phpRuntime) []toolDef {
	vers := phpRT.versions(ctx)
	phpArg := toolArg{Name: "php", Type: "php", Label: "PHP version", Help: "Default: the installer's first PHP.", Options: vers}
	hasDB := e.DB.Engine != ""

	specs := rpc.ToolSpecs()
	out := make([]toolDef, 0, len(specs))
	for _, sp := range specs {
		meta := toolCatalogMeta[sp.ID]
		siteKind := ""
		switch sp.Domain {
		case "new":
			siteKind = "new"
		case "site":
			siteKind = "existing"
		}
		args := []toolArg{}
		if sp.Domain != "" {
			args = append(args, toolArg{Name: "domain", Type: "domain", Label: "Domain", Help: meta.DomainHelp, Required: true})
		}
		if sp.PHP {
			args = append(args, phpArg)
		}
		if sp.DB && hasDB {
			args = append(args, toolArg{Name: "db", Type: "bool", Label: "Create a database and user"})
		}
		if isAppInstall(sp.ID) {
			args = append(args, toolArg{Name: "user", Type: "text", Label: "System user", Help: "Leave blank to generate a name."})
			if hasDB {
				args = append(args,
					toolArg{Name: "db_name", Type: "text", Label: "Database name", Help: "Leave blank to generate a name."},
					toolArg{Name: "db_user", Type: "text", Label: "Database user", Help: "Leave blank to generate a name."})
			}
		}
		if sp.Admin {
			args = append(args, toolArg{Name: "admin", Type: "wp_admin", Label: "Create the admin account now", Help: "Leave the password empty to have one generated and shown once."})
		}
		if sp.Settings {
			args = append(args, toolArg{Name: "settings", Type: "php_settings", Label: "Settings", Required: true, Help: "Fill in only what you want to change.", Fields: coresite.Settings})
		}
		out = append(out, toolDef{
			ID:          sp.ID,
			Label:       meta.Label,
			Description: meta.Description,
			Group:       meta.Group,
			Site:        siteKind,
			Confirm:     meta.Confirm,
			Args:        args,
		})
	}
	return out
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
	User        string            `json:"user" validate:"max=32"`
	DBName      string            `json:"db_name" validate:"max=32"`
	DBUser      string            `json:"db_user" validate:"max=32"`
	Domain      string            `json:"domain" validate:"omitempty,domain"`
	PHP         string            `json:"php" validate:"max=8"`
	DB          bool              `json:"db"`
	SSL         bool              `json:"ssl"`
	LetsEncrypt *httpsRequest     `json:"lets_encrypt" validate:"omitempty"`
	Admin       *toolAdminReq     `json:"admin" validate:"omitempty"`
	Settings    map[string]string `json:"settings" validate:"max=32,dive,keys,max=64,endkeys,max=256"`
}

type tools struct {
	https     httpsRequests
	creations siteCreations
	env       *state.Env
	h         *rpc.Client
	php       *phpRuntime
}

func (t *tools) list(c fiber.Ctx) error {
	ctx, cancel := context.WithTimeout(c.Context(), helperTimeout)
	defer cancel()
	return api.OK(c, toolCatalog(ctx, t.env, t.php))
}

func (t *tools) run(c fiber.Ctx) error {
	id := c.Params("tool")
	if _, ok := rpc.LookupToolSpec(id); !ok {
		return api.Err(fiber.StatusNotFound, "not_found", "unknown tool")
	}
	in, err := api.Bind[toolRunReq](c)
	if err != nil {
		return err
	}
	if in.SSL {
		switch {
		case !isAppInstall(id):
			return api.FieldErr("ssl", "is supported for WordPress and Laravel")
		case in.LetsEncrypt != nil:
			return api.FieldErr("lets_encrypt", "cannot be combined with ssl")
		}
	}
	if in.LetsEncrypt != nil {
		switch {
		case !isAppInstall(id):
			return api.FieldErr("lets_encrypt", "is supported for WordPress and Laravel")
		case !rpc.ValidEmail(in.LetsEncrypt.Email):
			return api.FieldErr("lets_encrypt.email", "must be a valid email address")
		}
	}
	a := rpc.ToolRunArgs{Tool: id, Domain: in.Domain, PHP: in.PHP, DB: in.DB, Settings: in.Settings, User: in.User, DBName: in.DBName, DBUser: in.DBUser}
	if in.Admin != nil {
		a.Admin = &rpc.WPAdmin{User: in.Admin.User, Email: in.Admin.Email, Password: in.Admin.Password, Title: in.Admin.Title}
	}
	var res rpc.ToolRunResult
	if isAppInstall(id) {
		res, err = t.creations.startApp(a, in.SSL, in.LetsEncrypt)
	} else {
		res, err = callHelper(toolHelperTimeout, asyncJobErr, func(ctx context.Context) (rpc.ToolRunResult, error) {
			return t.h.ToolsRun(ctx, a)
		})
	}
	if err != nil {
		return err
	}
	status := fiber.Map{"job": res.Job, "tool": id}
	auditOf(c).note("tool %s", allowlisted(id)) // a catalog id, never user input
	return c.Status(fiber.StatusAccepted).JSON(api.Envelope{Data: status})
}

func (t *tools) jobs(c fiber.Ctx) error {
	res, err := callHelper(toolHelperTimeout, asyncJobErr, t.h.ToolsList)
	if err != nil {
		return err
	}
	return api.OK(c, res.Jobs)
}

// job returns the status and the output from ?offset= (default 0). When the
// job has ended successfully the first call also carries `secrets` (database
// or login passwords meow generated); the helper forgets them after that.
func (t *tools) job(c fiber.Ctx) error {
	id := c.Params("id")
	if !rpc.ValidJobID(id) {
		return api.Err(fiber.StatusNotFound, "not_found", "no such job")
	}
	var off int64
	if v := c.Query("offset"); v != "" {
		var err error
		if off, err = strconv.ParseInt(v, 10, 64); err != nil || off < 0 {
			return api.FieldErr("offset", "must be a non-negative integer")
		}
	}
	res, err := callHelper(toolHelperTimeout, asyncJobErr, func(ctx context.Context) (rpc.ToolStatusResult, error) {
		return t.h.ToolsStatus(ctx, rpc.ToolStatusArgs{Job: id, Offset: off})
	})
	if err != nil {
		return err
	}
	return api.OK(c, res)
}

func (t *tools) jobHTTPS(c fiber.Ctx) error {
	id := c.Params("id")
	if !rpc.ValidJobID(id) {
		return api.Err(fiber.StatusNotFound, "not_found", "no such job")
	}
	data, err := t.https.toolStatus(c.Context(), id)
	if err != nil {
		return err
	}
	return api.OK(c, data)
}

func (t *tools) jobSite(c fiber.Ctx) error {
	id := c.Params("id")
	if !rpc.ValidJobID(id) {
		return api.Err(fiber.StatusNotFound, "not_found", "no such job")
	}
	data, err := t.creations.appStatus(c.Context(), id)
	if err != nil {
		return err
	}
	return api.OK(c, data)
}
