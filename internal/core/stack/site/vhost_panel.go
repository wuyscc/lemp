package site

import (
	"bytes"
	_ "embed"
	"text/template"
)

//go:embed vhost_panel.conf.tmpl
var panelVhostTmplSrc string

var panelVhostTmpl = template.Must(template.New("vhost_panel.conf.tmpl").Option("missingkey=error").Parse(panelVhostTmplSrc))

// PanelVhostRedirect is a single exact-match redirect rule in a panel vhost.
type PanelVhostRedirect struct {
	From string
	To   string
	Code int
}

// PanelVhostData holds the template inputs for rendering a meow-panel nginx vhost.
type PanelVhostData struct {
	Header         string
	Domain         string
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
	Redirects      []PanelVhostRedirect
	Snippet        string
	Snippets       []string
	HTTPSnippets   []string
	DisableIPv6    bool
}

// RenderPanelVhost renders a meow-panel nginx vhost configuration.
func RenderPanelVhost(data PanelVhostData) (string, error) {
	data.HTTPPort, data.HTTPSPort = Ports(data.HTTPPort, data.HTTPSPort)
	data.HTTPSAuthority = Authority("$host", data.HTTPSPort, DefaultHTTPSPort)
	var b bytes.Buffer
	if err := panelVhostTmpl.Execute(&b, data); err != nil {
		return "", err
	}
	return b.String(), nil
}
