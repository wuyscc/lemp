package site

import (
	"fmt"
	"strings"
)

const (
	defaultPoolHeader = "; Managed by meow-lemp"
	panelPoolHeader   = "; Managed by meow-panel; manual edits are overwritten."
)

// PoolIni is a single php_admin_value[Key] = Value directive in a PHP-FPM pool config.
type PoolIni struct {
	Key   string
	Value string
}

// poolConfig describes a per-site isolated PHP-FPM pool configuration file.
type poolConfig struct {
	Header      string // leading comments; defaults to "; Managed by meow-lemp"
	Name        string // pool section name
	User        string // pool process user & group, and socket listen.owner
	ListenGroup string // socket listen.group; defaults to User
	Sock        string // unix socket path

	PM          string // "ondemand" (default), "dynamic", or "static"
	MaxChildren int

	OpenBasedir string    // open_basedir path list
	SessionDir  string    // session.save_path directory
	TmpDir      string    // upload, temp and WSDL cache directory
	ErrorLog    string    // PHP's error_log
	AdminIni    []PoolIni // extra php_admin_value[...] directives
}

// renderPool renders a per-site PHP-FPM pool configuration file.
func renderPool(cfg poolConfig) string {
	header := cfg.Header
	if header == "" {
		header = defaultPoolHeader
	}
	pm := cfg.PM
	if pm == "" {
		pm = "ondemand"
	}
	listenGroup := cfg.ListenGroup
	if listenGroup == "" {
		listenGroup = cfg.User
	}

	var b strings.Builder
	fmt.Fprintf(&b, "%s\n[%s]\nuser = %s\ngroup = %s\nlisten = %s\nlisten.owner = %s\nlisten.group = %s\nlisten.mode = 0660\n\n",
		header, cfg.Name, cfg.User, cfg.User, cfg.Sock, cfg.User, listenGroup)

	fmt.Fprintf(&b, "pm = %s\npm.max_children = %d\n", pm, cfg.MaxChildren)
	switch pm {
	case "dynamic":
		start := max(1, cfg.MaxChildren/4)
		maxSpare := max(1, cfg.MaxChildren/2)
		fmt.Fprintf(&b, "pm.start_servers = %d\npm.min_spare_servers = 1\npm.max_spare_servers = %d\n",
			start, maxSpare)
	case "ondemand":
		b.WriteString("pm.process_idle_timeout = 10s\n")
	}
	b.WriteString("pm.max_requests = 500")

	if cfg.OpenBasedir != "" || cfg.SessionDir != "" || cfg.TmpDir != "" || cfg.ErrorLog != "" || len(cfg.AdminIni) > 0 {
		b.WriteByte('\n')
		if cfg.OpenBasedir != "" {
			fmt.Fprintf(&b, "\nphp_admin_value[open_basedir] = %s", cfg.OpenBasedir)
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
	}
	b.WriteByte('\n')
	return b.String()
}
