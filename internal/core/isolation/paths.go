package isolation

import (
	"fmt"
	"path/filepath"
	"regexp"
	"strings"

	"meow/internal/core/sys"
)

// Paths is the folder tree of an isolated site.
type Paths struct {
	Base, Code, Conf, NginxConf, PHPIni, Logs, NginxLogs, PHPLogs, Tmp, Sessions string
}

// Only these characters, because the name becomes a directory and is written
// into nginx and PHP-FPM configs.
var hostRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9.-]*[a-z0-9])?$`)

// Home is the directory that holds every isolated site.
func Home(root string) string { return sys.NewRoot(root).Path("meow") }

// PathsFor computes a site's paths from its domain; they are never taken from
// input.
func PathsFor(root, domain string) (Paths, error) {
	if !hostRe.MatchString(domain) || strings.Contains(domain, "..") {
		return Paths{}, fmt.Errorf("invalid domain %q", domain)
	}
	base := filepath.Join(Home(root), domain)
	conf := filepath.Join(base, "conf.d")
	logs := filepath.Join(base, "logs")
	return Paths{
		Base:      base,
		Code:      filepath.Join(base, "public_html"),
		Conf:      conf,
		NginxConf: filepath.Join(conf, "nginx"),
		PHPIni:    filepath.Join(conf, "php.ini"),
		Logs:      logs,
		NginxLogs: filepath.Join(logs, "nginx"),
		PHPLogs:   filepath.Join(logs, "php"),
		Tmp:       filepath.Join(base, "tmp"),
		Sessions:  filepath.Join(base, "sessions"),
	}, nil
}
