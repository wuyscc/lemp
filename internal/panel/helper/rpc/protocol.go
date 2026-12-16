// Package rpc defines the wire protocol, client, action/error constants,
// validation rules, and pure validation helpers shared between the panel
// server and the root helper daemon.
//
// Wire format: the client sends one JSON Request, the server answers with one
// JSON Response and closes the connection.
package rpc

import (
	"encoding/json"
	"time"

	"meow/internal/core/resolver"
	"meow/internal/core/stack/db"
	"meow/internal/core/stack/nginx/snippets"
	"meow/internal/core/stack/siteschedule"
)

const (
	ActionSvcControl      = "svc.control"
	ActionSvcObserve      = "svc.observe"
	ActionSvcList         = "svc.list"
	ActionSvcTest         = "svc.test"
	ActionNginxTestReload = "nginx.test_reload"
	ActionFSWriteAtomic   = "fs.write_atomic"

	ActionNginxWriteVhost  = "nginx.write_vhost"
	ActionNginxDeleteVhost = "nginx.delete_vhost"
	ActionNginxFileList    = "nginx.file.list"
	ActionNginxFileRead    = "nginx.file.read"
	ActionNginxFileTest    = "nginx.file.test"
	ActionNginxFileSave    = "nginx.file.save"

	ActionNginxSnippetList    = "nginx.snippet.list"
	ActionNginxSnippetPreview = "nginx.snippet.preview"
	ActionNginxSnippetApply   = "nginx.snippet.apply"
	ActionNginxSnippetRemove  = "nginx.snippet.remove"

	// ActionTimezoneGet reads the server's timezone and the names it accepts;
	// ActionTimezoneSet changes it (TimezoneArgs).
	ActionTimezoneGet = "system.timezone_get"
	ActionTimezoneSet = "system.timezone_set"

	// ActionACMEEmailGet reads the saved ACME contact email from the host
	// state file; ActionACMEEmailSet updates or clears it (ACMEEmailArgs).
	ActionACMEEmailGet = "system.acme_email_get"
	ActionACMEEmailSet = "system.acme_email_set"

	// ActionSystemSelfUpdate starts a detached `meow update` transient unit
	// (SelfUpdateResult).
	ActionSystemSelfUpdate       = "system.self_update"
	ActionSystemSelfUpdateStatus = "system.self_update_status"

	// ActionSiteLinkedDatabase reads the database created with a site.
	ActionSiteLinkedDatabase = "site.linked_database"

	ActionSiteCreate          = "site.create"
	ActionSitePrepareCreation = "site.prepare_creation"
	ActionSiteDatabase        = "site.database"
	ActionSiteIdentity        = "site.identity"
	ActionSiteWWW             = "site.www"
	ActionSiteRemove          = "site.remove"
	ActionSiteServing         = "site.serving"
	ActionSiteScan            = "site.scan"
	ActionPHPWritePool        = "php.write_pool"
	ActionPHPDeletePool       = "php.delete_pool"
	ActionPHPWriteIni         = "php.write_ini"
	ActionPHPPackages         = "php.packages"
	ActionPackageStatus       = "packages.status"
	ActionPackageCheck        = "packages.check"
	// ActionPackageSystem reads the cached list of every upgradable system
	// package; ActionPackageSystemCheck refreshes it first.
	ActionPackageSystem      = "packages.system"
	ActionPackageSystemCheck = "packages.system_check"
	// ActionPackageUpgrade starts a Package upgrade job (PackageUpgradeArgs).
	ActionPackageUpgrade = "packages.upgrade"
	ActionPHPExtList     = "php.ext.list"
	ActionPHPExtAdd      = "php.ext.add"
	ActionPHPExtRemove   = "php.ext.remove"
	ActionPHPList        = "php.list"
	ActionPHPLegacy      = "php.legacy"
	ActionPHPInstall     = "php.install"
	ActionPHPRemove      = "php.remove"
	ActionPHPDefault     = "php.default"

	ActionDBCreate          = "db.create"
	ActionDBDrop            = "db.drop"
	ActionDBUserCreate      = "dbuser.create"
	ActionDBUserSetPassword = "dbuser.set_password"
	ActionDBUserDrop        = "dbuser.drop"
	ActionDBGrantSet        = "dbgrant.set"
	ActionDBGrantRevoke     = "dbgrant.revoke"
	ActionDBList            = "db.list"
	ActionDBAdopt           = "db.adopt"
	// ActionDBNetworkGet reads the database server's Remote access setting
	// (DBNetworkInfo); ActionDBNetworkSet changes it (DBNetworkArgs) and
	// restarts the server.
	ActionDBNetworkGet = "db.network_get"
	ActionDBNetworkSet = "db.network_set"
	ActionDBLoggingGet = "db.logging_get"
	ActionDBLoggingSet = "db.logging_set"

	ActionCertIssue  = "cert.issue"
	ActionCertRenew  = "cert.renew"
	ActionCertUpload = "cert.upload"
	ActionCertRemove = "cert.remove"
	ActionCertList   = "cert.list"
	ActionCertGet    = "cert.get"

	ActionLogList = "log.list"
	ActionLogTail = "log.tail"

	ActionFSList   = "fs.list"
	ActionFSRead   = "fs.read"
	ActionFSWrite  = "fs.write"
	ActionFSMkdir  = "fs.mkdir"
	ActionFSDelete = "fs.delete"
	ActionFSRename = "fs.rename"
	ActionFSUpload = "fs.upload"

	ActionCronWrite = "cron.write"

	ActionBackupRun     = "backup.run"
	ActionBackupList    = "backup.list"
	ActionBackupDelete  = "backup.delete"
	ActionBackupRestore = "backup.restore"

	ActionBackupPush         = "backup.push"
	ActionBackupPull         = "backup.pull"
	ActionBackupRemoteList   = "backup.remote_list"
	ActionBackupRemoteDelete = "backup.remote_delete"
	ActionBackupTargetTest   = "backup.target_test"

	ActionSecurityFail2ban   = "security.fail2ban"
	ActionFail2banChange     = "security.fail2ban.change"
	ActionSecurityFirewall   = "security.firewall"
	ActionSecuritySSH        = "security.ssh"
	ActionSecuritySSHStage   = "security.ssh.stage"
	ActionSecurityNFT        = "security.nft"
	ActionSecurityNFTStage   = "security.nft.stage"
	ActionSecurityFinish     = "security.finish"
	ActionSecurityProbes     = "security.probes"
	ActionSecurityProbesSet  = "security.probes.set"
	ActionProbeMonitor       = "security.probe_monitor"
	ActionProbeMonitorSet    = "security.probe_monitor.configure"
	ActionProbeMonitorAction = "security.probe_monitor.action"

	ActionClamAV          = "security.clamav"
	ActionClamAVConfigure = "security.clamav.configure"
	ActionClamAVInstall   = "security.clamav.install"
	ActionClamAVScan      = "security.clamav.scan"
	ActionClamAVUpdate    = "security.clamav.update"
	ActionClamAVJob       = "security.clamav.job"
	ActionClamAVReport    = "security.clamav.report"
)

// Error codes returned in Response.Error.Code.
const (
	CodeBadRequest          = "bad_request" // malformed, oversized or too-slow request
	CodeForbidden           = "forbidden"   // peer uid not allowed
	CodeUnknownAction       = "unknown_action"
	CodeInvalidArgs         = "invalid_args"
	CodePathEscape          = "path_escape" // path outside the allowed roots
	CodeExecFailed          = "exec_failed"
	CodeNginxTestFailed     = "nginx_test_failed"
	CodePHPTestFailed       = "php_test_failed"      // php-fpm -t rejected the config; rolled back
	CodeDBExists            = "db_exists"            // database or user already exists on the server
	CodeDBFailed            = "db_failed"            // DB client failed; message is "ERROR <n> (<state>)" or the exit status only
	CodeDBDropUnknown       = "db_drop_unknown"      // connection failed before the drop outcome could be confirmed
	CodeDBNetworkNotTaken   = "db_network_not_taken" // db.network_set: the server did not take the setting; the previous one was restored
	CodeDBNetworkEdited     = "db_network_edited"    // db.network_set: the network option file was edited by hand; left as it is
	CodeCertInvalid         = "cert_invalid"         // uploaded/issued cert or key rejected; Field is "cert" or "key"
	CodeACMEFailed          = "acme_failed"          // message is one of the ACMEReason* tokens
	CodeBusy                = "busy"                 // another long-running operation is still in flight
	CodeConflict            = "conflict"             // nginx.*_vhost: conf.d/<domain>.conf exists and is not the panel's to change
	CodeVhostUserEdited     = "vhost_user_edited"
	CodeNoCert              = "no_certificate"
	CodeCertUnusable        = "cert_unusable"
	CodeAppURL              = "app_url_failed"
	CodeNoSite              = "no_site"
	CodeCertInUse           = "in_use"
	CodeACMEExists          = "acme_exists"
	CodeCustomExists        = "custom_exists"
	CodeNoDocRoot           = "no_docroot"
	CodeNotACME             = "not_acme"
	CodeNotFound            = "not_found"
	CodeIsolationOff        = "isolation_off"
	CodeSiteIdentityChanged = "site_identity_changed"
	CodeSiteFilesExist      = "site_files_exist"
	CodeUserTaken           = "user_taken"
	CodeExists              = "exists"         // fs.*: the target already exists
	CodeNotEmpty            = "not_empty"      // fs.delete: directory is not empty and recursive was not set
	CodeTooLarge            = "too_large"      // fs.*: file over the edit/upload cap
	CodeBinary              = "binary"         // fs.read: not valid UTF-8 text
	CodeBadPassphrase       = "bad_passphrase" // backup.restore: the archive is encrypted and the passphrase is missing or wrong
	CodeBadArchive          = "bad_archive"    // backup.restore: corrupt archive or an entry the restore refuses
	CodeNoSpace             = "no_space"       // backup.*: not enough free disk space
	CodeTimeout             = "timeout"
	CodeIO                  = "io_error"
	CodeInternal            = "internal"
)

const (
	MaxRequestBytes = 2 << 20
	MaxContentBytes = 1 << 20
)

type Request struct {
	Action string          `json:"action"`
	Args   json.RawMessage `json:"args,omitempty"`
}

type Response struct {
	OK    bool            `json:"ok"`
	Data  json.RawMessage `json:"data,omitempty"`
	Error *Error          `json:"error,omitempty"`
}

type Error struct {
	Code              string `json:"code"`
	Field             string `json:"field,omitempty"`
	Message           string `json:"message"`
	CleanupIncomplete bool   `json:"cleanup_incomplete,omitempty"`
}

func (e *Error) Error() string {
	if e.Field != "" {
		return e.Code + ": " + e.Field + ": " + e.Message
	}
	return e.Code + ": " + e.Message
}

// SvcControlArgs: Unit must be one of the units allowlisted from env.json;
// Op is start|stop|restart|reload|status.
type SvcControlArgs struct {
	Unit string `json:"unit"`
	Op   string `json:"op"`
	// WithStatus requests the managed inventory row after a successful action.
	WithStatus bool `json:"with_status,omitempty"`
}

// SvcControlResult.State is the systemd ActiveState, set only for Op status.
type SvcControlResult struct {
	State   string   `json:"state,omitempty"`
	Service *Service `json:"service,omitempty"`
}

// SvcTestArgs: Unit must be an allowlisted nginx or php-fpm unit.
type SvcTestArgs struct {
	Unit string `json:"unit"`
}

// SvcTestResult is the output of `nginx -t` or `<fpm_bin> -t`.
type SvcTestResult struct {
	OK     bool   `json:"ok"`
	Output string `json:"output"`
}

// NginxTestReloadResult.Output is the output of `nginx -t`.
type NginxTestReloadResult struct {
	Output string `json:"output"`
}

// WriteAtomicArgs: Path must be absolute, clean and inside an allowed root;
// its parent directory must exist. Mode 0 keeps the existing file's mode
// (0644 for new files). Ownership is kept from the existing file, or taken
// from the parent directory for new files.
type WriteAtomicArgs struct {
	Path    string `json:"path"`
	Content string `json:"content"`
	Mode    uint32 `json:"mode,omitempty"`
}

// SiteCreateArgs provisions a new isolated site account and folder tree.
type SiteCreateArgs struct {
	Domain      string `json:"domain"`
	User        string `json:"user,omitempty"`
	CreationKey string `json:"creation_key,omitempty"`
}

// SitePrepareCreationArgs describes the host work of a reserved Creation attempt.
type SitePrepareCreationArgs struct {
	SiteCreateArgs
	Database *SiteCreationDatabase `json:"database,omitempty"`
	Serving  *SiteServingArgs      `json:"serving,omitempty"`
}

type SiteCreationDatabase struct {
	Name string `json:"name,omitempty"`
	User string `json:"user,omitempty"`
}

type SitePrepareCreationResult struct {
	SiteInfo
	Database *db.Provisioned `json:"database,omitempty"`
}

// SiteInfo describes the account and base directory of a site.
type SiteInfo struct {
	HostID string `json:"host_id,omitempty"`
	Domain string `json:"domain"`
	User   string `json:"user"`
	Dir    string `json:"dir"`
	Reused bool   `json:"reused,omitempty"`
}

type SiteDatabaseArgs struct {
	Domain      string `json:"domain"`
	CreationKey string `json:"creation_key"`
	DBName      string `json:"db_name,omitempty"`
	DBUser      string `json:"db_user,omitempty"`
}

type SiteIdentityArgs struct {
	Domain string `json:"domain"`
	User   string `json:"user"`
}

// SiteRemoveArgs selects panel retirement or compensation for an unfinished creation.
// DeleteDatabase, like DeleteFiles, needs HostID: after the site is retired
// the helper drops the database and account created with it, when the
// ownership ledger holds both.
type SiteRemoveArgs struct {
	Domain         string `json:"domain"`
	HostID         string `json:"host_id,omitempty"`
	User           string `json:"user,omitempty"`
	DeleteFiles    bool   `json:"delete_files,omitempty"`
	DeleteDatabase bool   `json:"delete_database,omitempty"`
	Adopted        bool   `json:"adopted,omitempty"`
	CreationKey    string `json:"creation_key,omitempty"`
}

// SiteRemoveResult reports the database part of a removal; the site is
// removed either way. Database is the database and account that were
// dropped. DatabaseWarning says why a requested drop failed; they remain.
type SiteRemoveResult struct {
	Database        *SiteDatabaseRef `json:"database,omitempty"`
	DatabaseWarning string           `json:"database_warning,omitempty"`
}

// TimezoneArgs is the IANA zone name to set, such as "Europe/Berlin".
type TimezoneArgs struct {
	Zone string `json:"zone"`
}

// TimezoneInfo is the server's current zone and every zone name it accepts.
// After a change, NginxRestarting reports that an nginx restart is scheduled
// a few seconds later (so its logs follow), which may drop the panel's
// connection briefly.
type TimezoneInfo struct {
	Zone            string   `json:"zone"`
	Zones           []string `json:"zones"`
	NginxRestarting bool     `json:"nginx_restarting,omitempty"`
}

// ACMEEmailArgs sets or clears the default ACME contact email.
type ACMEEmailArgs struct {
	Email string `json:"email"`
}

// ACMEEmailInfo is the saved default ACME contact email ("" when unset).
type ACMEEmailInfo struct {
	Email string `json:"email"`
}

// DBNetworkArgs turns the database server's Remote access on or off.
// Remote is required.
type DBNetworkArgs struct {
	Remote *bool `json:"remote"`
}

// DBNetworkInfo is the database server's Remote access state: what the
// panel's option file says and what the running server reports.
type DBNetworkInfo struct {
	Engine string `json:"engine"`
	// File is the panel's network option file. Setting is what it says:
	// "unset" (no file: the engine's defaults apply), "local", "remote" or
	// "custom" (edited by hand; the panel leaves it alone).
	File    string `json:"file"`
	Setting string `json:"setting"`
	// Live is nil when the server could not be asked (it is down).
	Live *DBNetworkLive `json:"live,omitempty"`
	// Firewall is nil when it could not be checked.
	Firewall *DBFirewallHint `json:"firewall,omitempty"`
}

// DBNetworkLive is what the running server reports.
type DBNetworkLive struct {
	BindAddress    string `json:"bind_address"`
	Port           int    `json:"port"`
	SkipNetworking bool   `json:"skip_networking"`
	XPlugin        bool   `json:"x_plugin"`
	XBindAddress   string `json:"x_bind_address,omitempty"`
	XPort          int    `json:"x_port,omitempty"`
	// Public: the server accepts TCP connections on an interface other
	// than loopback (its port or the X Plugin's).
	Public bool `json:"public"`
}

// DBFirewallHint is a best-effort look at ufw and firewalld: whether one
// is active and whether one of its rules names the server's port or the
// mysql service. nftables rules are not read.
type DBFirewallHint struct {
	Active   bool   `json:"active"`
	Backend  string `json:"backend,omitempty"`
	PortRule bool   `json:"port_rule"`
}

// SiteDatabaseRef names the database and account created with a site
// (site.linked_database answers null when there is none).
type SiteDatabaseRef struct {
	Name string `json:"name"`
	User string `json:"user"`
}

// VhostArgs: the helper renders <nginx>/conf.d/<domain>.conf (the installer's
// layout, see docs/INIT-CONTRACT.md) from these fields; raw nginx text is
// never accepted. Root is the doc root relative to <sites_root>/<domain> ("" =
// that dir); it is created if missing. PHP is an installed version ("" =
// static site). SSL serves the domain's installed certificate over HTTPS. An existing conf.d/<domain>.conf that is not
// panel-managed is refused with CodeConflict unless Adopt is set and the file
// is an installer vhost (meow-lemp header): the caller has imported the site
// and accepted that the file is re-rendered.
type VhostArgs struct {
	Domain            string     `json:"domain"`
	PHP               string     `json:"php,omitempty"`
	Root              string     `json:"root,omitempty"`
	Redirects         []Redirect `json:"redirects,omitempty"`
	BasicAuth         *BasicAuth `json:"basic_auth,omitempty"`
	SSL               bool       `json:"ssl,omitempty"`
	HTTPPort          int        `json:"http_port,omitempty"`
	HTTPSPort         int        `json:"https_port,omitempty"`
	AppType           string     `json:"app_type,omitempty"`
	PreviousAppOrigin string     `json:"previous_app_origin,omitempty"`
	CheckCertificate  bool       `json:"check_certificate,omitempty"`
	Adopt             bool       `json:"adopt,omitempty"`
	// WWW sets whether the vhost also serves www.<domain>. Nil keeps what the
	// current vhost does; a new vhost then serves www only when that name
	// resolves. Adding www to an HTTPS vhost whose certificate does not cover
	// it is CodeCertUnusable.
	WWW *bool `json:"www,omitempty"`
	// WWWKeepUnknown: when a new vhost detects www and the lookup fails
	// without an answer, keep www. The panel sets it when it re-enables a
	// site, whose earlier vhost may have served www; a missing record still
	// leaves www out.
	WWWKeepUnknown bool `json:"www_keep_unknown,omitempty"`
	// ResetEdited re-renders a vhost whose file carries the user-edited mark,
	// discarding the hand edits (the user chose "reset to template").
	ResetEdited bool `json:"reset_edited,omitempty"`
	// Snippets are names of the site's enabled snippets (nginx.snippet.apply
	// wrote their files first): the vhost includes them. A name that is not in
	// the catalogue is CodeInvalidArgs; a missing file fails nginx -t and rolls back.
	Snippets []string `json:"snippets,omitempty"`
}

// nginx.snippet.*: the snippet library (internal/core/stack/nginx/snippets).
// A snippet renders to conf.d/snippets/<domain>--<name>.conf (inside the
// server block) and, for http-level parts, <domain>--<name>.http.conf. Enable:
// snippet.apply, then write_vhost with the name in Snippets. Disable:
// write_vhost without it, then snippet.remove (removing a file a live vhost
// still includes fails nginx -t and is rolled back).

// NginxSnippetListArgs: Domain is optional; when set, Applied is filled.
type NginxSnippetListArgs struct {
	Domain string `json:"domain,omitempty"`
}

// NginxSnippetInfo is one catalogue entry: the catalogue's own type, whose
// JSON is the wire format (name, title, description, http, vars; a var's kind
// is int bool enum size duration path upstream origin). Applied: its file
// exists for Domain and carries the snippet header.
type NginxSnippetInfo struct {
	snippets.Snippet
	Applied bool `json:"applied"`
}

// NginxSnippetListResult is nginx.snippet.list.
type NginxSnippetListResult struct {
	Snippets []NginxSnippetInfo `json:"snippets"`
}

type SelfUpdateArgs struct {
	Version string `json:"version"`
	SHA256  string `json:"sha256"`
}

// SelfUpdateResult is returned by ActionSystemSelfUpdate.
type SelfUpdateResult struct {
	Unit string `json:"unit"`
	ID   string `json:"id"`
}

type SelfUpdateStatusArgs struct {
	ID string `json:"id" validate:"required"`
}

type SelfUpdateStatus struct {
	Version string `json:"version"`
	State   string `json:"state"`
}

// NginxSnippetArgs: Vars are string values (missing ones take the default).
// Reset (apply, remove) acts on a file that lacks the snippet header (edited
// by hand) instead of refusing with CodeConflict.
type NginxSnippetArgs struct {
	Domain string            `json:"domain"`
	Name   string            `json:"name"`
	Vars   map[string]string `json:"vars,omitempty"`
	Reset  bool              `json:"reset,omitempty"`
}

// NginxSnippetFile is a rendered file; Name is relative to conf.d.
type NginxSnippetFile struct {
	Name    string `json:"name"`
	Content string `json:"content"`
}

// NginxSnippetResult is nginx.snippet.preview and .apply: the files, the
// resolved variables (defaults filled in; store these) and nginx's output of
// the staged test. A bad variable is CodeInvalidArgs naming it; nginx
// rejecting the result is CodeNginxTestFailed with nginx's text.
type NginxSnippetResult struct {
	Files  []NginxSnippetFile `json:"files"`
	Vars   map[string]string  `json:"vars"`
	Output string             `json:"output"`
}

// nginx.file.*: a raw editor for conf.d/*.conf and conf.d/snippets/*.conf
// (never nginx.conf, 00-lemp.conf or the panel's own vhost). Name is relative
// to conf.d: "site.conf" or "snippets/x.conf". Content is capped at
// MaxContentBytes. test stages the file in a copy of the nginx tree and runs
// `nginx -t` there; save does that, then writes it for real (nginx -t, reload,
// restore on failure). A failed test is CodeNginxTestFailed with nginx's text.

// NginxFileArgs names one editable file (nginx.file.read).
type NginxFileArgs struct {
	Name string `json:"name"`
}

// NginxFileSaveArgs is the new content of Name (nginx.file.test, nginx.file.save).
type NginxFileSaveArgs struct {
	Name    string `json:"name"`
	Content string `json:"content"`
}

// NginxFile is one editable file. State: "managed" (the panel renders it),
// "user-edited" (rendered once, hand-edited since), "installer" (the
// installer's vhost), "snippet" (written by nginx.snippet.apply),
// "snippet-orphan" (a snippet file of a domain that no longer has a site; the
// next site removal deletes it) or "" (anything else).
type NginxFile struct {
	Name  string `json:"name"`
	Size  int64  `json:"size"`
	State string `json:"state"`
}

// NginxFileListResult is nginx.file.list.
type NginxFileListResult struct {
	Files []NginxFile `json:"files"`
}

// NginxFileReadResult is nginx.file.read.
type NginxFileReadResult struct {
	Name    string `json:"name"`
	Content string `json:"content"`
	State   string `json:"state"`
}

// NginxFileTestResult is nginx.file.test on success: nginx's own output.
type NginxFileTestResult struct {
	Output string `json:"output"`
}

// DeleteVhostArgs: Adopt as in VhostArgs (deleting an imported installer vhost).
type DeleteVhostArgs struct {
	Domain string `json:"domain"`
	Adopt  bool   `json:"adopt,omitempty"`
}

// ScannedSite is an installer-made vhost in conf.d that the panel does not
// manage (site.scan, read-only). Root is the doc root relative to
// <sites_root>/<domain>. Importable false says why in Reason.
type ScannedSite struct {
	HostID     string `json:"host_id,omitempty"`
	Domain     string `json:"domain"`
	User       string `json:"user,omitempty"`
	Dir        string `json:"dir,omitempty"`
	Type       string `json:"type"` // php | static | wordpress | laravel
	PHP        string `json:"php"`  // "" = none
	Root       string `json:"root"`
	SSL        bool   `json:"ssl"`
	HTTPPort   int    `json:"http_port"`
	HTTPSPort  int    `json:"https_port"`
	Importable bool   `json:"importable"`
	Reason     string `json:"reason,omitempty"`
}

// SiteWWWResult is site.www: whether the site's vhost serves www.<domain>
// (its server_name lists it). The vhost is the source of truth; site.serving
// changes it through VhostArgs.WWW.
type SiteWWWResult struct {
	WWW bool `json:"www"`
	// DNS is whether www.<domain> resolves: WWWDNSResolves, WWWDNSMissing or
	// WWWDNSUnknown. Empty unless SiteWWWArgs.CheckDNS asked for it.
	DNS string `json:"dns,omitempty"`
}

// SiteWWWArgs is site.www. CheckDNS also looks up www.<domain>.
type SiteWWWArgs struct {
	Domain   string `json:"domain"`
	CheckDNS bool   `json:"check_dns,omitempty"`
}

// What a www.<domain> lookup found (SiteWWWResult.DNS).
const (
	WWWDNSResolves = "resolves" // it has an address
	WWWDNSMissing  = "missing"  // NXDOMAIN or no address
	WWWDNSUnknown  = "unknown"  // the lookup failed (timeout, no resolver)
)

// WWWDNSOf is the SiteWWWResult.DNS for a lookup status.
func WWWDNSOf(status resolver.Status) string {
	switch status {
	case resolver.Found:
		return WWWDNSResolves
	case resolver.NotFound:
		return WWWDNSMissing
	}
	return WWWDNSUnknown
}

// WWWDNSStatus is the lookup status a SiteWWWResult.DNS names; anything but
// WWWDNSResolves or WWWDNSMissing says nothing about the record.
func WWWDNSStatus(dns string) resolver.Status {
	switch dns {
	case WWWDNSResolves:
		return resolver.Found
	case WWWDNSMissing:
		return resolver.NotFound
	}
	return resolver.Unknown
}

type SiteScanResult struct {
	Sites []ScannedSite `json:"sites"`
}

// SiteScanArgs optionally looks up the active site created by a specific panel app job.
type SiteScanArgs struct {
	Domain      string `json:"domain,omitempty"`
	CreationKey string `json:"creation_key,omitempty"`
}

// Redirect: exact-path match From (absolute path) to To (absolute path or
// http(s) URL) with Code 301 or 302.
type Redirect struct {
	From string `json:"from"`
	To   string `json:"to"`
	Code int    `json:"code"`
}

// BasicAuth: one htpasswd user with a bcrypt Hash (computed by the panel).
type BasicAuth struct {
	User string `json:"user"`
	Hash string `json:"hash"`
}

type DomainArgs struct {
	Domain string `json:"domain"`
}

// PoolArgs: the helper renders a per-site PHP-FPM pool running as web_user
// with open_basedir <sites_root>/<domain>/:/tmp/. Ini keys: see IniLimits.
type PoolArgs struct {
	Domain      string         `json:"domain"`
	PHP         string         `json:"php"`
	PM          string         `json:"pm"`
	MaxChildren int            `json:"max_children"`
	Ini         map[string]int `json:"ini,omitempty"`
}

type DeletePoolArgs struct {
	Domain string `json:"domain"`
	PHP    string `json:"php"`
}

// SiteServingArgs describes a site’s desired serving configuration. A nil
// Vhost removes it. PreviousPHP identifies a pool to retire if it is replaced.
type SiteServingArgs struct {
	Domain      string     `json:"domain"`
	PreviousPHP string     `json:"previous_php,omitempty"`
	Adopt       bool       `json:"adopt,omitempty"`
	Vhost       *VhostArgs `json:"vhost,omitempty"`
	Pool        *PoolArgs  `json:"pool,omitempty"`
}

// IniArgs: per-version php.ini overrides (keys: see IniLimits); empty removes
// the panel's drop-in.
type IniArgs struct {
	PHP string         `json:"php"`
	Ini map[string]int `json:"ini"`
}

// PHPExtListArgs lists loaded PHP modules for PHP.
type PHPExtListArgs struct {
	PHP string `json:"php"`
}

// PHPExtListResult is the sorted list of loaded PHP modules.
type PHPExtListResult struct {
	Extensions []string `json:"extensions"`
}

// PHPExtArgs installs or removes PHP extensions for PHP.
type PHPExtArgs struct {
	PHP          string   `json:"php"`
	Extensions   []string `json:"extensions"`
	ExactPackage bool     `json:"exact_package,omitempty"`
}

// DB actions: the helper builds every SQL statement itself from these typed,
// allowlisted fields (see db.go); raw SQL is never accepted. Passwords are
// never echoed in responses or errors.

// DBCreateArgs: Charset and Collation must be a pair from Charsets.
type DBCreateArgs struct {
	Name      string `json:"name"`
	Charset   string `json:"charset"`
	Collation string `json:"collation"`
}

type DBNameArgs struct {
	Name string `json:"name"`
}

// DBUserArgs creates a user or sets its password. Host is one of DBHosts.
type DBUserArgs struct {
	User     string `json:"user"`
	Host     string `json:"host"`
	Password string `json:"password"`
}

type DBUserRef struct {
	User string `json:"user"`
	Host string `json:"host"`
}

// DBGrantArgs replaces the user's privileges on one database. Privileges is a
// preset (read_only, read_write, all) or a comma separated list from the
// privilege allowlist such as "SELECT, INSERT" (db.ParsePrivileges); never
// global, never GRANT OPTION.
type DBGrantArgs struct {
	DB         string `json:"db"`
	User       string `json:"user"`
	Host       string `json:"host"`
	Privileges string `json:"privileges"`
}

// DBAdoptArgs registers an object that already exists on the server in the
// ownership ledger: exactly one of DB, or User (with Host). It runs no
// mutating SQL.
type DBAdoptArgs struct {
	DB   string `json:"db,omitempty"`
	User string `json:"user,omitempty"`
	Host string `json:"host,omitempty"`
}

// DBListResult is what db.list returns: the live server's contents. Managed
// means the ownership ledger knows the object. Privileges are the server's
// own names (e.g. "ALL PRIVILEGES").
type DBListResult struct {
	Databases []DBListDatabase `json:"databases"`
	Users     []DBListUser     `json:"users"`
	Grants    []DBListGrant    `json:"grants"`
	Ownership *DBOwnership     `json:"ownership,omitempty"`
}

// DBOwnership includes names missing from the live inventory. A panel can
// use it to reconcile a deletion whose helper response was lost.
type DBOwnership struct {
	Databases []string `json:"databases"`
	Users     []string `json:"users"`
}

type DBListDatabase struct {
	Name      string `json:"name"`
	Charset   string `json:"charset"`
	Collation string `json:"collation"`
	Managed   bool   `json:"managed"`
}

type DBListUser struct {
	User    string `json:"user"`
	Host    string `json:"host"`
	Managed bool   `json:"managed"`
}

type DBListGrant struct {
	DB         string   `json:"db"`
	User       string   `json:"user"`
	Host       string   `json:"host"`
	Privileges []string `json:"privileges"`
}

// DBGrantRef removes all of the user's privileges on one database.
type DBGrantRef struct {
	DB   string `json:"db"`
	User string `json:"user"`
	Host string `json:"host"`
}

// Certificates: Let's Encrypt certificates are certbot's (/etc/letsencrypt/live/<domain>/,
// issued and renewed by certbot, the installer's ACME client); uploaded ones
// are the panel's own, in <CertDir>/<domain>/{fullchain.pem,privkey.pem,source}.
// Directories are derived from the validated domain only. At most one
// certificate exists per domain. issue, renew and upload require a vhost
// <NginxDir>/<domain>.conf. Private keys never leave the helper (only
// cert.upload carries one, inbound).

// CertIssueArgs: Email (optional) is the Let's Encrypt contact, used when
// certbot has no account yet; it falls back to the installer's acme_email.
type CertIssueArgs struct {
	Domain string `json:"domain"`
	Email  string `json:"email,omitempty"`
}

// CertUploadArgs: Cert is a PEM chain (leaf first), Key one unencrypted PEM key.
type CertUploadArgs struct {
	Domain string `json:"domain"`
	Cert   string `json:"cert"`
	Key    string `json:"key"`
}

// CertInfo is a certificate's public metadata, parsed from the files.
type CertInfo struct {
	Domain      string    `json:"domain"`
	Source      string    `json:"source"` // acme (certbot) | custom (uploaded)
	Names       []string  `json:"names"`
	Issuer      string    `json:"issuer"`
	Serial      string    `json:"serial"`
	Fingerprint string    `json:"fingerprint"` // hex SHA-256 of the leaf DER
	NotBefore   time.Time `json:"not_before"`
	NotAfter    time.Time `json:"not_after"`
}

// CertIssueResult is cert.issue (and cert.renew): the certificate, and
// WWWSkipped when www.<domain> had no DNS record, so the certificate leaves
// it out and the vhost no longer serves it.
type CertIssueResult struct {
	CertInfo
	WWWSkipped bool `json:"www_skipped,omitempty"`
}

type CertGetResult struct {
	Certificate *CertInfo `json:"certificate"`
	CoversSite  bool      `json:"covers_site"`
}

type CertListResult struct {
	Certs []CertInfo `json:"certs"`
}

// File manager (fs.list/read/write/mkdir/delete/rename/upload). Every path is
// a site Domain plus a Path relative to <sites_root>/<domain> ("" is the site
// root where that makes sense); see ValidFilePath. All access goes through
// os.OpenRoot, so symlinks and ".." cannot leave the site directory.
//
// Size caps follow the 2 MiB request frame (MaxRequestBytes): fs.read/fs.write
// carry text as a JSON string, which can grow ~6x when every byte needs a
// \uXXXX escape, so MaxEditBytes is 256 KiB. fs.upload carries bytes as base64
// (4/3 growth), so MaxUploadBytes is 1 MiB. Larger transfers would need a
// chunked protocol, which the one-request-per-connection wire format does not
// have.
const (
	MaxEditBytes   = 256 << 10
	MaxUploadBytes = 1 << 20
	MaxListEntries = 2000
	MaxPathLen     = 1024
	MaxNameLen     = 200 // leaves room for the ".<name>.tmp-<hex>" temp file within NAME_MAX
	MaxPathDepth   = 32
)

type FileArgs struct {
	Domain string `json:"domain"`
	Path   string `json:"path"`
}

type FSEntry struct {
	Name  string `json:"name"`
	Type  string `json:"type"` // file | dir | symlink | other
	Size  int64  `json:"size"`
	Mode  string `json:"mode"` // octal permission bits, e.g. "0640"
	MTime int64  `json:"mtime"`
}

type FSListResult struct {
	Entries   []FSEntry `json:"entries"`
	Truncated bool      `json:"truncated,omitempty"` // more than MaxListEntries
}

type FSReadResult struct {
	Content string `json:"content"`
	Size    int64  `json:"size"`
	Mode    string `json:"mode"`
	MTime   int64  `json:"mtime"`
}

// FSWriteArgs creates or atomically replaces a text file. An existing file
// keeps its owner and mode.
type FSWriteArgs struct {
	Domain  string `json:"domain"`
	Path    string `json:"path"`
	Content string `json:"content"`
}

// FSUploadArgs stores Data (base64, at most MaxUploadBytes decoded) at Path.
// An existing file is replaced only with Overwrite.
type FSUploadArgs struct {
	Domain    string `json:"domain"`
	Path      string `json:"path"`
	Data      string `json:"data"`
	Overwrite bool   `json:"overwrite,omitempty"`
}

// FSDeleteArgs removes a file, symlink or empty directory. A non-empty
// directory needs Recursive. The site root itself is never deletable.
type FSDeleteArgs struct {
	Domain    string `json:"domain"`
	Path      string `json:"path"`
	Recursive bool   `json:"recursive,omitempty"`
}

// FSRenameArgs moves From to To within one site; To must not exist.
type FSRenameArgs struct {
	Domain string `json:"domain"`
	From   string `json:"from"`
	To     string `json:"to"`
}

// Cron: the helper renders /etc/cron.d/lemp-<domain> (dots become '_', which
// run-parts-style cron requires) from typed entries; users never supply a
// command line.

const (
	CronPHP     = siteschedule.PHP     // php <site>/<Script>
	CronArtisan = siteschedule.Artisan // php <site>/artisan schedule:run
)

const MaxCronEntries = 20

// CronEntry: Schedule is five numeric fields or @hourly|@daily|@weekly|
// @monthly|@yearly. Script is a .php path relative to the site directory
// (kind php only). Disabled entries are written commented out.
type CronEntry = siteschedule.Entry

// CronWriteArgs replaces the site's cron file; no entries removes it.
type CronWriteArgs struct {
	Domain  string      `json:"domain"`
	HostID  string      `json:"host_id,omitempty"`
	PHP     string      `json:"php,omitempty"`
	Entries []CronEntry `json:"entries"`
}

// Backups (backup.run/list/delete/restore). The helper writes archives
// <id>.tar.zst (or <id>.tar.zst.age when encrypted) into its fixed BackupDir
// (root-only, never taken from requests); only metadata crosses the socket.
// Ids are generated by the helper: <domain>_<UTC yyyymmddThhmmssZ>_<8 hex>.

const MaxBackupDBs = 20

// BackupRunArgs archives <sites_root>/<Domain> plus a dump of each of DBs
// (databases the helper created). A non-empty Passphrase encrypts the archive
// with age (scrypt); the passphrase is never logged or stored by the helper.
type BackupRunArgs struct {
	Domain     string   `json:"domain"`
	DBs        []string `json:"dbs,omitempty"`
	Passphrase string   `json:"passphrase,omitempty"`
}

// BackupInfo describes one archive. SHA256 (hex of the stored bytes) is only
// set in the backup.run result; Skipped counts site entries left out
// (symlinks, special files, names the file manager would refuse).
type BackupInfo struct {
	ID        string    `json:"id"`
	Domain    string    `json:"domain"`
	Created   time.Time `json:"created"`
	Size      int64     `json:"size"`
	Encrypted bool      `json:"encrypted"`
	SHA256    string    `json:"sha256,omitempty"`
	Skipped   int       `json:"skipped,omitempty"`
}

type BackupListResult struct {
	Backups []BackupInfo `json:"backups"`
}

type BackupIDArgs struct {
	ID string `json:"id"`
}

// BackupRestoreArgs restores the site files and/or the database dumps of an
// archive. Files overwrite same-named files; nothing is deleted.
type BackupRestoreArgs struct {
	ID         string `json:"id"`
	Files      bool   `json:"files"`
	DB         bool   `json:"db"`
	Passphrase string `json:"passphrase,omitempty"`
}

type BackupRestoreResult struct {
	Files int      `json:"files"`
	DBs   []string `json:"dbs"`
}

// Remote targets (backup.push/pull/remote_list/remote_delete/target_test).
// Every call carries the full TargetSpec including credentials; errors are
// the fixed Code* target tokens (see target.go), never remote text.

// BackupPushArgs uploads the local archive ID. The result's SHA256 is that of
// the bytes sent; the stored size on the target is verified by the helper.
type BackupPushArgs struct {
	ID     string     `json:"id"`
	Target TargetSpec `json:"target"`
}

type BackupPushResult struct {
	Name   string `json:"name"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

// BackupPullArgs downloads archive ID into the local backup dir (no-op when
// it is already there). A non-empty SHA256 (hex of the stored bytes) is verified.
type BackupPullArgs struct {
	ID     string     `json:"id"`
	SHA256 string     `json:"sha256,omitempty"`
	Target TargetSpec `json:"target"`
}

type BackupPullResult struct {
	Size      int64 `json:"size"`
	Encrypted bool  `json:"encrypted"`
}

type BackupRemoteListArgs struct {
	Target TargetSpec `json:"target"`
}

type BackupRemoteDeleteArgs struct {
	ID        string     `json:"id"`
	Target    TargetSpec `json:"target"`
	Encrypted *bool      `json:"encrypted,omitempty"` // nil allows either archive format
}

type TargetTestArgs struct {
	Target TargetSpec `json:"target"`
}

// TargetTestResult: for an sftp target without a pinned host key only
// Fingerprint is set (nothing but the SSH key exchange happened; no
// credentials were sent). Otherwise Writable reports that a temporary object
// was stored and removed.
type TargetTestResult struct {
	Fingerprint string `json:"fingerprint,omitempty"`
	Pinned      bool   `json:"pinned"`
	Writable    bool   `json:"writable"`
}

// Tools: a fixed allowlist of `meow` subcommands run as background jobs (see
// tools.go and docs/INIT-CONTRACT.md). The helper builds argv itself from the
// typed ToolRunArgs; nothing from a request is ever a shell string.
const (
	ActionToolsRun    = "tools.run"
	ActionToolsStatus = "tools.status"
	ActionToolsList   = "tools.list"
)

// Tool ids accepted by tools.run.
const (
	ToolWPInstall       = "wp_install"
	ToolLaravelNew      = "laravel_new"
	ToolPMAInstall      = "pma_install"
	ToolPMARemove       = "pma_remove"
	ToolComposerInstall = "composer_install"
	ToolPHPSet          = "php_set"
	ToolPHPShow         = "php_show"
	ToolTuneShow        = "tune_show"
	ToolStatus          = "status"
	ToolVerify          = "verify"
	ToolVersions        = "versions"
)

// Job states.
const (
	ToolRunning = "running"
	ToolOK      = "ok"
	ToolFailed  = "failed"
	ToolTimeout = "timeout"
)

// ToolSpec describes one allowlisted tool, its UI metadata, and the request fields it accepts.
// Domain is "" (none), "new" (vhost must not exist) or "site" (vhost must exist).
type ToolSpec struct {
	ID          string
	Label       string
	Description string
	Group       string // apps | pma | php | maintenance
	Confirm     bool
	Domain      string
	DomainHelp  string
	AppInstall  bool
	PHP         bool
	DB          bool
	Admin       bool
	Settings    bool
}

// ToolRunArgs: which fields a tool accepts is fixed per tool (see ToolSpecs);
// a field the tool does not take is refused. Domain is a valid FQDN, PHP an
// installed version, Settings keys come from meow's own allowlist
// (PHPSettingKeys). Admin (wp_install only) is optional; its password goes to
// meow through the environment, never argv, and is masked in job output.
type ToolRunArgs struct {
	User        string            `json:"user,omitempty" validate:"max=32"`
	DBName      string            `json:"db_name,omitempty" validate:"max=32"`
	DBUser      string            `json:"db_user,omitempty" validate:"max=32"`
	Tool        string            `json:"tool"`
	Domain      string            `json:"domain,omitempty" validate:"omitempty,domain"`
	PHP         string            `json:"php,omitempty" validate:"max=8"`
	DB          bool              `json:"db,omitempty"` // laravel_new
	Admin       *WPAdmin          `json:"admin,omitempty" validate:"omitempty"`
	Settings    map[string]string `json:"settings,omitempty" validate:"max=32,dive,keys,max=64,endkeys,max=256"` // php_set
	CreationKey string            `json:"creation_key,omitempty"`                                                // panel application installs only
}

// WPAdmin is the optional `wp core install` account. User is required when
// Admin is given; an empty Password makes meow generate one (surfaced once).
type WPAdmin struct {
	User     string `json:"user" validate:"required,max=60"`
	Email    string `json:"email,omitempty" validate:"max=254"`
	Password string `json:"password,omitempty" validate:"max=128"`
	Title    string `json:"title,omitempty" validate:"max=100"`
}

type ToolRunResult struct {
	Job string `json:"job"`
}

type ToolStatusArgs struct {
	Job    string `json:"job"`
	Offset int64  `json:"offset,omitempty"`
}

// ToolJob is a job's summary. ExitCode is -1 until it ends (and when meow
// could not be started or was killed).
type ToolJob struct {
	ID         string     `json:"id"`
	Tool       string     `json:"tool"`
	Domain     string     `json:"domain,omitempty"`
	State      string     `json:"state"`
	ExitCode   int        `json:"exit_code"`
	StartedAt  time.Time  `json:"started_at"`
	FinishedAt *time.Time `json:"finished_at"`
}

// ToolSecret is a value meow generated and saved in its credentials file,
// handed over once with the first status call after the job succeeded.
type ToolSecret struct {
	Label string `json:"label"`
	Value string `json:"value"`
}

// CodePHPInUse is the job error code for removal blocked by site references.
const CodePHPInUse = "php_in_use"

type PHPVersionInfo struct {
	CurrentIni map[string]string `json:"current_ini,omitempty"`
	Version    string            `json:"version"`
	FPMService string            `json:"fpm_service"`
	Active     bool              `json:"active"`
	Default    bool              `json:"default"`
}

type PHPListArgs struct {
	InventoryOnly bool   `json:"inventory_only,omitempty"`
	Version       string `json:"version,omitempty"`
}

type PHPListResult struct {
	Versions  []PHPVersionInfo `json:"versions"`
	Available []string         `json:"available"`
}

type PHPLegacyVersion struct {
	Version string `json:"version"`
	EOL     string `json:"eol,omitempty"`
}

type PHPLegacyResult struct {
	Versions []PHPLegacyVersion `json:"versions"`
}

// PackageUpgradeArgs selects the scope of a package upgrade: "lemp" or
// "system".
type PackageUpgradeArgs struct {
	Scope string `json:"scope"`
}

type PHPInstallArgs struct {
	PHP      string `json:"php"`
	AllowEOL bool   `json:"allow_eol,omitempty"`
}

type PHPVersionArgs struct {
	PHP   string `json:"php"`
	Force bool   `json:"force,omitempty"`
}

// ToolStatusResult: Output is the captured text from byte Offset (clamped to
// what is still retained; Truncated says the start was dropped) up to
// NextOffset, which is the Offset for the next call.
type ToolStatusResult struct {
	ToolJob
	ErrorCode  string       `json:"error_code,omitempty"`
	Output     string       `json:"output"`
	Offset     int64        `json:"offset"`
	NextOffset int64        `json:"next_offset"`
	Truncated  bool         `json:"truncated"`
	Secrets    []ToolSecret `json:"secrets,omitempty"`
}

type ToolListResult struct {
	Jobs []ToolJob `json:"jobs"`
}
