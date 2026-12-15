package rpc

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"slices"
	"unicode"

	"meow/internal/core/isolation"
	"meow/internal/core/stack/db"
	"meow/internal/core/stack/site"
)

// toolCatalog is the whole allowlist in display order. wp_install and
// laravel_new create a new site and refuse an existing vhost, so they require
// the domain to be free.
var toolCatalog = []ToolSpec{
	{
		ID: ToolWPInstall, Label: "Install WordPress", Group: "apps",
		Description: "Creates a panel-managed WordPress site with a database and wp-cli. Use a domain without an existing site.",
		Domain:      "new", DomainHelp: "A new domain: meow creates its nginx site.",
		AppInstall: true, PHP: true, Admin: true,
	},
	{
		ID: ToolLaravelNew, Label: "New Laravel project", Group: "apps",
		Description: "Creates a new site with a Laravel project via Composer (meow laravel new). The domain must not have a site yet.",
		Domain:      "new", DomainHelp: "A new domain: meow creates its nginx site.",
		AppInstall: true, PHP: true, DB: true,
	},
	{
		ID: ToolPMAInstall, Label: "Install phpMyAdmin", Group: "pma",
		Description: "Downloads phpMyAdmin (checksum verified) and serves it on its own domain behind basic auth.",
		Domain:      "new", DomainHelp: "A new domain for phpMyAdmin.",
	},
	{
		ID: ToolPMARemove, Label: "Remove phpMyAdmin", Group: "pma", Confirm: true,
		Description: "Removes phpMyAdmin, its vhost, pool, user, and basic-auth login.",
	},
	{
		ID: ToolPHPSet, Label: "Change PHP settings", Group: "php",
		Description: "meow php set: values kept across meow tune. The panel's own PHP page (zz-meow-panel.ini) loads later and wins for the keys both set.",
		PHP:         true, Settings: true,
	},
	{
		ID: ToolPHPShow, Label: "Show PHP settings", Group: "php",
		Description: "meow php show: the effective values.",
		PHP:         true,
	},
	{
		ID: ToolComposerInstall, Label: "Install Composer", Group: "maintenance",
		Description: "Installs Composer with its installer signature verified (kept if already installed).",
	},
	{
		ID: ToolTuneShow, Label: "Preview tuning", Group: "maintenance",
		Description: "meow tune --show: what the installer would set for this server's RAM and CPUs. Changes nothing.",
	},
	{
		ID: ToolStatus, Label: "Installer status", Group: "maintenance",
		Description: "meow status: versions, sites and what is installed.",
	},
	{
		ID: ToolVerify, Label: "Verify installer files", Group: "maintenance",
		Description: "meow verify: checks the installed meow-lemp files against its manifest.",
	},
	{
		ID: ToolVersions, Label: "Installable versions", Group: "maintenance",
		Description: "meow versions: PHP and database versions with LTS/EOL status.",
	},
}

var toolSpecs = func() map[string]ToolSpec {
	m := make(map[string]ToolSpec, len(toolCatalog))
	for _, sp := range toolCatalog {
		m[sp.ID] = sp
	}
	return m
}()

// ToolSpecs returns the allowlisted tool specifications in catalog order.
func ToolSpecs() []ToolSpec { return slices.Clone(toolCatalog) }

// ToolIDs lists the tool ids tools.run accepts.
func ToolIDs() []string {
	ids := make([]string, 0, len(toolSpecs))
	for id := range toolSpecs {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
}

// LookupToolSpec returns the allowlisted ToolSpec for id, if any.
func LookupToolSpec(id string) (ToolSpec, bool) {
	sp, ok := toolSpecs[id]
	return sp, ok
}

var (
	jobIDRe     = regexp.MustCompile(`^[0-9a-f]{16}$`)
	adminUserRe = regexp.MustCompile(`^[A-Za-z0-9._@-]{1,60}$`)
)

// ValidJobID reports whether id matches the 16-hex-char tool job ID format.
func ValidJobID(id string) bool { return jobIDRe.MatchString(id) }

// AppJobID gives the panel and helper the same job identity before dispatch.
func AppJobID(creationKey string) string {
	sum := sha256.Sum256([]byte(creationKey))
	return hex.EncodeToString(sum[:8])
}

func toolFieldErr(field, reason string) *Error {
	return &Error{Code: CodeInvalidArgs, Field: field, Message: reason}
}

// Printable reports whether every rune in s is printable.
func Printable(s string) bool {
	for _, r := range s {
		if !unicode.IsPrint(r) {
			return false
		}
	}
	return true
}

// CheckToolRunArgs performs pure spec and format validation on a ToolRunArgs
// without touching host state (installed PHP versions, DB engine, or vhosts).
func CheckToolRunArgs(a ToolRunArgs) *Error {
	sp, ok := LookupToolSpec(a.Tool)
	if !ok {
		return toolFieldErr("tool", "unknown tool")
	}
	if a.DBName != "" || a.DBUser != "" {
		if !sp.AppInstall || (sp.DB && !a.DB) {
			return toolFieldErr("db", "select database creation to set a name")
		}
		if a.DBName != "" && !db.ValidName(a.DBName) {
			return toolFieldErr("db_name", "invalid database name")
		}
		if a.DBUser != "" && !db.ValidUser(a.DBUser) {
			return toolFieldErr("db_user", "invalid database user")
		}
	}
	if a.User != "" && (!sp.AppInstall || !isolation.ValidUser(a.User)) {
		return toolFieldErr("user", "invalid system user")
	}
	switch {
	case sp.Domain == "" && a.Domain != "":
		return toolFieldErr("domain", "not used by this tool")
	case sp.Domain != "" && !ValidDomain(a.Domain):
		return toolFieldErr("domain", "must be a valid domain")
	case a.CreationKey != "" && (!sp.AppInstall || !isolation.ValidCreationKey(a.CreationKey)):
		return toolFieldErr("creation_key", "invalid application creation key")
	case !sp.PHP && a.PHP != "":
		return toolFieldErr("php", "not used by this tool")
	case !sp.DB && a.DB:
		return toolFieldErr("db", "not used by this tool")
	case !sp.Admin && a.Admin != nil:
		return toolFieldErr("admin", "not used by this tool")
	case !sp.Settings && a.Settings != nil:
		return toolFieldErr("settings", "not used by this tool")
	case sp.Settings && len(a.Settings) == 0:
		return toolFieldErr("settings", "at least one setting is required")
	}
	for k, v := range a.Settings {
		if !site.ValidSetting(k, v) {
			return toolFieldErr("settings."+k, "not an allowed setting or value")
		}
	}
	if ad := a.Admin; ad != nil {
		switch {
		case !adminUserRe.MatchString(ad.User):
			return toolFieldErr("admin.user", "1-60 characters: letters, digits and . _ @ -")
		case ad.Email != "" && !ValidEmail(ad.Email):
			return toolFieldErr("admin.email", "must be a valid email address")
		case ad.Password != "" && (len(ad.Password) < 8 || len(ad.Password) > 128 || !Printable(ad.Password)):
			return toolFieldErr("admin.password", "8-128 printable characters")
		case len(ad.Title) > 100 || !Printable(ad.Title):
			return toolFieldErr("admin.title", "at most 100 printable characters")
		}
	}
	return nil
}
