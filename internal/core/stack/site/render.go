package site

import (
	"bytes"
	_ "embed"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"text/template"

	"meow/internal/core/isolation"
	"meow/internal/core/render"
	"meow/internal/core/stack/nginx"
	"meow/templates"
)

//go:embed vhost_panel.conf.tmpl
var panelVhostTmplSrc string

var panelVhostTmpl = template.Must(template.New("vhost_panel.conf.tmpl").Option("missingkey=error").Parse(panelVhostTmplSrc))

// VhostStyle selects which nginx vhost a Serving renders.
type VhostStyle int

const (
	// PanelVhost is the panel-managed vhost: the one the panel writes, and
	// the one a panel application install creates.
	PanelVhost VhostStyle = iota
	// InstallerVhost is the vhost of `meow site add` (templates/vhost-<type>.conf):
	// HTTP on port 80 only, without HTTPS, basic auth, redirects or nginx snippets.
	InstallerVhost
)

// VhostRedirect is a single exact-match redirect rule in a panel vhost.
type VhostRedirect struct {
	From string
	To   string
	Code int
}

// Serving describes the serving configuration of an isolated site: the facts
// its nginx vhost and PHP-FPM pool are rendered from. The CLI and the panel
// each fill it from their own facts; the rest (header, socket, log files, the
// site's include, meow's PHP snippet, IPv6) is derived here.
type Serving struct {
	Entry isolation.Entry
	Paths isolation.Paths
	// Type is php, static, wordpress or laravel.
	Type string
	// PHP is the version recorded in the vhost header and served by the pool;
	// "" = none. A static site has no socket or pool whatever it records.
	PHP string
	// SockDir is where the PHP version's FPM sockets live.
	SockDir string
	// Names is the server_name (the www alias rule's ServerName).
	Names   string
	DocRoot string
	// VhostDir is nginx's conf.d, which holds meow's PHP snippet.
	VhostDir string
	Style    VhostStyle

	// The rest is for a PanelVhost only.
	HTTPPort, HTTPSPort int
	CertDir             string // the certificate to serve over HTTPS; "" = HTTP only
	Htpasswd            string // the basic auth password file; "" = no basic auth
	Redirects           []VhostRedirect
	Snippets            []string // nginx snippets included in the server block
	HTTPSnippets        []string // nginx snippets included at http level
}

// Sock is the PHP-FPM socket of the site, "" when it serves no PHP. It is
// named per version so two pools of one domain (during a version switch)
// never share a socket.
func (s Serving) Sock() string {
	if s.Type == "static" || s.PHP == "" {
		return ""
	}
	return IsolatedSock(s.SockDir, s.PHP, s.Entry.ID)
}

// Vhost renders the site's nginx vhost (conf.d/<domain>.conf) in its Style.
func (s Serving) Vhost() (string, error) {
	accessLog := filepath.Join(s.Paths.NginxLogs, "access.log")
	errorLog := filepath.Join(s.Paths.NginxLogs, "error.log")
	if s.Style == InstallerVhost {
		return s.installerVhost(accessLog, errorLog)
	}
	data := panelVhostData{
		Header:       Header(s.Type, s.PHP, s.Paths.Code),
		AppType:      s.Type,
		Names:        s.Names,
		DocRoot:      s.DocRoot,
		Sock:         s.Sock(),
		AccessLog:    accessLog,
		ErrorLog:     errorLog,
		CertDir:      s.CertDir,
		BasicAuth:    s.Htpasswd != "",
		Htpasswd:     s.Htpasswd,
		Redirects:    s.Redirects,
		Snippet:      Vhosts{Dir: s.VhostDir}.Snippet(),
		Snippets:     s.Snippets,
		HTTPSnippets: s.HTTPSnippets,
		DisableIPv6:  !nginx.HasIPv6(),
	}
	if s.Paths.NginxConf != "" {
		data.Include = filepath.Join(s.Paths.NginxConf, "*.conf")
	}
	data.HTTPPort, data.HTTPSPort = Ports(s.HTTPPort, s.HTTPSPort)
	data.HTTPSAuthority = Authority("$host", data.HTTPSPort, DefaultHTTPSPort)
	var b bytes.Buffer
	if err := panelVhostTmpl.Execute(&b, data); err != nil {
		return "", err
	}
	return b.String(), nil
}

func (s Serving) installerVhost(accessLog, errorLog string) (string, error) {
	if s.HTTPPort != 0 || s.HTTPSPort != 0 || s.CertDir != "" || s.Htpasswd != "" ||
		len(s.Redirects) != 0 || len(s.Snippets) != 0 || len(s.HTTPSnippets) != 0 {
		return "", errors.New("an installer vhost has no ports, HTTPS, basic auth, redirects or nginx snippets")
	}
	body, err := render.FS(templates.FS, "vhost-"+s.Type+".conf", map[string]string{
		"DOMAIN":    s.Entry.Domain,
		"NAMES":     s.Names,
		"DOCROOT":   s.DocRoot,
		"SOCK":      s.Sock(),
		"PMA":       "",
		"SNIPPETS":  s.VhostDir + "/snippets",
		"ACCESSLOG": accessLog,
		"ERRORLOG":  errorLog,
		"CUSTOM":    "    include " + s.Paths.NginxConf + "/*.conf;\n",
	})
	if err != nil {
		return "", err
	}
	return installHeader(s.Type, s.PHP, s.Paths.Code) + body, nil
}

// panelVhostData holds the template inputs of a PanelVhost.
type panelVhostData struct {
	Header         string
	HTTPPort       int
	HTTPSPort      int
	HTTPSAuthority string
	AppType        string
	Names          string
	DocRoot        string
	Sock           string
	AccessLog      string
	ErrorLog       string
	Include        string
	CertDir        string
	BasicAuth      bool
	Htpasswd       string
	Redirects      []VhostRedirect
	Snippet        string
	Snippets       []string
	HTTPSnippets   []string
	DisableIPv6    bool
}

// Pool renders the site's PHP-FPM pool. It rebuilds the isolation settings
// from the site account and paths, then applies the current site ini
// (conf.d/php.ini, whose ignored lines it returns) and any explicit panel
// tuning. A nil tuning selects the CLI defaults.
func (s Serving) Pool(tuning *PoolTuning) (body string, ignored []string, err error) {
	sock := s.Sock()
	if sock == "" {
		return "", nil, fmt.Errorf("%s serves no PHP, so it has no PHP-FPM pool", s.Entry.Domain)
	}
	e, paths := s.Entry, s.Paths
	ini, err := os.ReadFile(paths.PHPIni)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", nil, err
	}
	cfg := PoolConfig{
		Domain:      e.Domain,
		Name:        "meow-" + e.Domain,
		User:        e.User,
		ListenGroup: isolation.WebUser,
		Sock:        sock,
		PM:          "ondemand",
		MaxChildren: 5,
		OpenBasedir: paths.Code + "/:" + paths.Tmp + "/:" + paths.Sessions + "/",
		SessionDir:  paths.Sessions,
		TmpDir:      paths.Tmp,
		ErrorLog:    filepath.Join(paths.PHPLogs, "error.log"),
		// Debian's cron cleans only its own session directory.
		AdminIni: []PoolIni{{Key: "session.gc_probability", Value: "1"}},
	}
	siteIni, ignored := ParseSiteIni(ini)
	cfg.AdminIni = append(cfg.AdminIni, siteIni...)
	if tuning != nil {
		cfg.Header = panelPoolHeader
		switch tuning.PM {
		case "static", "dynamic", "ondemand":
			cfg.PM = tuning.PM
		}
		if tuning.MaxChildren >= PoolMinChildren && tuning.MaxChildren <= PoolMaxChildren {
			cfg.MaxChildren = tuning.MaxChildren
		}
		for _, override := range tuning.Ini {
			if !validPoolOverride(override) {
				continue
			}
			if i := slices.IndexFunc(cfg.AdminIni, func(p PoolIni) bool { return p.Key == override.Key }); i >= 0 {
				cfg.AdminIni[i] = override
			} else {
				cfg.AdminIni = append(cfg.AdminIni, override)
			}
			cfg.Header += "\n" + panelPoolOverride + override.Key + " = " + override.Value
		}
	}
	return RenderPool(cfg), ignored, nil
}
