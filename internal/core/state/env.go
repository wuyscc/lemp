// Package state loads the installer-written /etc/lemp/env.json.
package state

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// PHP describes one installed PHP version. The directory/binary fields are
// optional in env.json and default per family (see defaults).
type PHP struct {
	Ver        string `json:"ver"`
	FPMService string `json:"fpm_service"`
	FPMBin     string `json:"fpm_bin,omitempty"`
	PoolDir    string `json:"pool_dir,omitempty"` // PHP-FPM pool include dir
	IniDir     string `json:"ini_dir,omitempty"`  // FPM php.ini drop-in (conf.d) dir
	SockDir    string `json:"sock_dir,omitempty"` // where per-site FPM sockets live
}

// DB is the database server ("" engine = none installed). Socket, Client and
// DefaultsFile are optional and default per family/engine (see defaults).
type DB struct {
	Engine       string `json:"engine"` // mariadb | mysql | ""
	Service      string `json:"service"`
	Socket       string `json:"socket,omitempty"`        // server unix socket
	Client       string `json:"client,omitempty"`        // CLI client: mariadb, mysql or an absolute path
	DefaultsFile string `json:"defaults_file,omitempty"` // client option file with root credentials, if needed
}

type Env struct {
	Family       string `json:"family"` // debian | rhel
	OS           string `json:"os"`
	NginxConfDir string `json:"nginx_conf_dir"`
	SitesRoot    string `json:"sites_root"`
	WebUser      string `json:"web_user"`
	PHP          []PHP  `json:"php"`
	DB           DB     `json:"db"`
}

var (
	verRe  = regexp.MustCompile(`^[0-9]\.[0-9]{1,2}$`)
	userRe = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`)
	// Paths end up in generated nginx/FPM config, so only plain characters.
	pathRe = regexp.MustCompile(`^(/[A-Za-z0-9._-]+)+$`)
)

func Load(path string) (*Env, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return parseEnv(path, b)
}

func parseEnv(path string, b []byte) (*Env, error) {
	var e Env
	if err := json.Unmarshal(b, &e); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	if err := e.validate(); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &e, nil
}

func (e *Env) validate() error {
	if e.Family != "debian" && e.Family != "rhel" {
		return fmt.Errorf("family must be debian or rhel, got %q", e.Family)
	}
	if !cleanPath(e.NginxConfDir) || !cleanPath(e.SitesRoot) {
		return fmt.Errorf("nginx_conf_dir and sites_root must be clean absolute paths")
	}
	if !userRe.MatchString(e.WebUser) {
		return fmt.Errorf("invalid web_user %q", e.WebUser)
	}
	seen := map[string]bool{}
	for i := range e.PHP {
		p := &e.PHP[i]
		if !verRe.MatchString(p.Ver) || seen[p.Ver] {
			return fmt.Errorf("invalid or duplicate php version %q", p.Ver)
		}
		seen[p.Ver] = true
		p.defaults(e.Family)
		for _, d := range []string{p.FPMBin, p.PoolDir, p.IniDir, p.SockDir} {
			if !cleanPath(d) {
				return fmt.Errorf("php %s: invalid path %q", p.Ver, d)
			}
		}
	}
	return e.DB.validate(e.Family)
}

func (d *DB) validate(family string) error {
	if d.Engine == "" {
		if *d != (DB{}) && *d != (DB{Service: d.Service}) {
			return fmt.Errorf("db: fields set without an engine")
		}
		return nil
	}
	if d.Engine != "mariadb" && d.Engine != "mysql" {
		return fmt.Errorf("db: engine must be mariadb or mysql, got %q", d.Engine)
	}
	if d.Socket == "" {
		d.Socket = "/run/mysqld/mysqld.sock"
		if family == "rhel" {
			d.Socket = "/var/lib/mysql/mysql.sock"
		}
	}
	if d.Client == "" {
		d.Client = d.Engine
	}
	// MySQL on EL has a generated root password the installer keeps in /root/.my.cnf;
	// everywhere else root authenticates over the socket.
	if d.DefaultsFile == "" && d.Engine == "mysql" && family == "rhel" {
		d.DefaultsFile = "/root/.my.cnf"
	}
	if !cleanPath(d.Socket) || (d.DefaultsFile != "" && !cleanPath(d.DefaultsFile)) {
		return fmt.Errorf("db: socket and defaults_file must be clean absolute paths")
	}
	if d.Client != "mariadb" && d.Client != "mysql" && !cleanPath(d.Client) {
		return fmt.Errorf("db: client must be mariadb, mysql or an absolute path, got %q", d.Client)
	}
	return nil
}

// defaults fills unset fields with the installer's layout: Sury/ondrej on
// debian, Remi SCL packages on rhel.
func (p *PHP) defaults(family string) {
	v, vv := p.Ver, strings.ReplaceAll(p.Ver, ".", "")
	d := [4]string{"/usr/sbin/php-fpm" + v, "/etc/php/" + v + "/fpm/pool.d", "/etc/php/" + v + "/fpm/conf.d", "/run/php"}
	if family == "rhel" {
		d = [4]string{"/opt/remi/php" + vv + "/root/usr/sbin/php-fpm", "/etc/opt/remi/php" + vv + "/php-fpm.d",
			"/etc/opt/remi/php" + vv + "/php.d", "/var/opt/remi/php" + vv + "/run/php-fpm"}
	}
	for i, f := range []*string{&p.FPMBin, &p.PoolDir, &p.IniDir, &p.SockDir} {
		if *f == "" {
			*f = d[i]
		}
	}
}

func cleanPath(p string) bool {
	return pathRe.MatchString(p) && filepath.Clean(p) == p
}
