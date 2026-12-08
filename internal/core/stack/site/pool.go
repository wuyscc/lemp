package site

import (
	"fmt"
	"path/filepath"
	"strings"
)

const (
	defaultPoolHeader = "; Managed by meow-lemp"
	panelPoolHeader   = "; Managed by meow-panel; manual edits are overwritten."
)

// PoolSpec defines the file and socket naming layout for per-site PHP-FPM pools.
type PoolSpec struct {
	// Header is the leading comment line (without trailing newline).
	// Defaults to "; Managed by meow-lemp" when empty.
	Header string

	// SockName formats the socket filename (without directory) for a PHP
	// version and domain. Defaults to "php<ver>-fpm-<domain>.sock" when nil.
	SockName func(phpVer, domain string) string

	// ConfName formats the pool config filename (without directory) for a
	// domain. Defaults to "<domain>.conf" when nil.
	ConfName func(domain string) string
}

// DefaultPoolSpec is the installer's per-site PHP-FPM pool layout
// (<sockDir>/php<ver>-fpm-<domain>.sock, <poolDir>/<domain>.conf).
var DefaultPoolSpec = PoolSpec{
	Header:   defaultPoolHeader,
	SockName: defaultSockName,
	ConfName: defaultConfName,
}

// PanelPoolSpec is the meow-panel helper's per-site PHP-FPM pool layout
// (<sockDir>/lemp-<domain>-php<XY>.sock, <poolDir>/lemp-<domain>.conf).
var PanelPoolSpec = PoolSpec{
	Header:   panelPoolHeader,
	SockName: panelSockName,
	ConfName: panelConfName,
}

func defaultSockName(phpVer, domain string) string {
	return fmt.Sprintf("php%s-fpm-%s.sock", phpVer, domain)
}

func defaultConfName(domain string) string {
	return domain + ".conf"
}

func panelSockName(phpVer, domain string) string {
	return "lemp-" + domain + "-php" + strings.ReplaceAll(phpVer, ".", "") + ".sock"
}

func panelConfName(domain string) string {
	return "lemp-" + domain + ".conf"
}

// SockPath returns the full unix socket path for phpVer and domain under sockDir.
func (s PoolSpec) SockPath(sockDir, phpVer, domain string) string {
	fn := s.SockName
	if fn == nil {
		fn = defaultSockName
	}
	return filepath.Join(sockDir, fn(phpVer, domain))
}

// ConfFile returns the pool config filename (without directory) for domain.
func (s PoolSpec) ConfFile(domain string) string {
	fn := s.ConfName
	if fn == nil {
		fn = defaultConfName
	}
	return fn(domain)
}

// ConfPath returns the full pool config path for domain under poolDir.
func (s PoolSpec) ConfPath(poolDir, domain string) string {
	return filepath.Join(poolDir, s.ConfFile(domain))
}

// PoolSockPath returns the default per-site PHP-FPM socket path under sockDir.
func PoolSockPath(sockDir, phpVer, domain string) string {
	return DefaultPoolSpec.SockPath(sockDir, phpVer, domain)
}

// PoolConfPath returns the default per-site PHP-FPM pool config path under poolDir.
func PoolConfPath(poolDir, domain string) string {
	return DefaultPoolSpec.ConfPath(poolDir, domain)
}

// PoolIni is a single php_value[Key] = Value directive in a PHP-FPM pool config.
type PoolIni struct {
	Key   string
	Value string
}

// PoolConfig describes a per-site PHP-FPM pool configuration file.
type PoolConfig struct {
	Header      string // leading comment line; defaults to "; Managed by meow-lemp"
	Domain      string
	Name        string // pool section name; defaults to Domain
	User        string // pool process user & group
	ListenUser  string // socket listen.owner & listen.group; defaults to User
	ListenGroup string // socket listen.group; defaults to ListenUser
	Sock        string // unix socket path

	PM                 string // "dynamic" (default), "static", or "ondemand"
	MaxChildren        int
	StartServers       int    // used when PM == "dynamic"; defaults to max(1, MaxChildren/4)
	MinSpareServers    int    // used when PM == "dynamic"; defaults to 1
	MaxSpareServers    int    // used when PM == "dynamic"; defaults to max(1, MaxChildren/2)
	ProcessIdleTimeout string // used when PM == "ondemand"; defaults to "10s"
	MaxRequests        int    // defaults to 500 when <= 0

	SiteDir     string    // if non-empty with SessionDir, emits open_basedir
	SessionDir  string    // if non-empty, emits session.save_path (and open_basedir if SiteDir is set)
	OpenBasedir string    // if non-empty, the whole open_basedir, replacing SiteDir's
	TmpDir      string    // if non-empty, upload, temp and WSDL cache directory
	ErrorLog    string    // if non-empty, PHP's error_log
	AdminIni    []PoolIni // extra php_admin_value[...] directives
	Ini         []PoolIni // extra php_value[...] directives
}

// RenderPool renders a per-site PHP-FPM pool configuration file.
func RenderPool(cfg PoolConfig) string {
	header := cfg.Header
	if header == "" {
		header = defaultPoolHeader
	}
	listenUser := cfg.ListenUser
	if listenUser == "" {
		listenUser = cfg.User
	}
	pm := cfg.PM
	if pm == "" {
		pm = "dynamic"
	}
	maxReq := cfg.MaxRequests
	if maxReq <= 0 {
		maxReq = 500
	}

	name := cfg.Name
	if name == "" {
		name = cfg.Domain
	}

	listenGroup := cfg.ListenGroup
	if listenGroup == "" {
		listenGroup = listenUser
	}

	var b strings.Builder
	fmt.Fprintf(&b, "%s\n[%s]\nuser = %s\ngroup = %s\nlisten = %s\nlisten.owner = %s\nlisten.group = %s\nlisten.mode = 0660\n\n",
		header, name, cfg.User, cfg.User, cfg.Sock, listenUser, listenGroup)

	fmt.Fprintf(&b, "pm = %s\npm.max_children = %d\n", pm, cfg.MaxChildren)
	switch pm {
	case "dynamic":
		start := cfg.StartServers
		if start <= 0 {
			start = max(1, cfg.MaxChildren/4)
		}
		minSpare := cfg.MinSpareServers
		if minSpare <= 0 {
			minSpare = 1
		}
		maxSpare := cfg.MaxSpareServers
		if maxSpare <= 0 {
			maxSpare = max(1, cfg.MaxChildren/2)
		}
		fmt.Fprintf(&b, "pm.start_servers = %d\npm.min_spare_servers = %d\npm.max_spare_servers = %d\n",
			start, minSpare, maxSpare)
	case "ondemand":
		idle := cfg.ProcessIdleTimeout
		if idle == "" {
			idle = "10s"
		}
		fmt.Fprintf(&b, "pm.process_idle_timeout = %s\n", idle)
	}
	fmt.Fprintf(&b, "pm.max_requests = %d", maxReq)

	hasAdmin := cfg.SessionDir != "" || cfg.OpenBasedir != "" || cfg.TmpDir != "" || cfg.ErrorLog != "" || len(cfg.AdminIni) > 0
	if hasAdmin || len(cfg.Ini) > 0 {
		b.WriteByte('\n')
		if cfg.OpenBasedir != "" {
			fmt.Fprintf(&b, "\nphp_admin_value[open_basedir] = %s", cfg.OpenBasedir)
		} else if cfg.SiteDir != "" && cfg.SessionDir != "" {
			fmt.Fprintf(&b, "\nphp_admin_value[open_basedir] = %s/:/tmp/:%s/", cfg.SiteDir, cfg.SessionDir)
		}
		if cfg.SessionDir != "" {
			fmt.Fprintf(&b, "\nphp_admin_value[session.save_path] = %s", cfg.SessionDir)
		}
		if cfg.TmpDir != "" {
			for _, key := range []string{"upload_tmp_dir", "sys_temp_dir", "soap.wsdl_cache_dir"} {
				fmt.Fprintf(&b, "\nphp_admin_value[%s] = %s", key, cfg.TmpDir)
			}
		}
		if cfg.ErrorLog != "" {
			fmt.Fprintf(&b, "\nphp_admin_value[error_log] = %s", cfg.ErrorLog)
		}
		for _, kv := range cfg.AdminIni {
			fmt.Fprintf(&b, "\nphp_admin_value[%s] = %s", kv.Key, kv.Value)
		}
		for _, kv := range cfg.Ini {
			fmt.Fprintf(&b, "\nphp_value[%s] = %s", kv.Key, kv.Value)
		}
	}
	b.WriteByte('\n')
	return b.String()
}
