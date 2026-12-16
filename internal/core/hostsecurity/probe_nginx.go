package hostsecurity

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"meow/internal/core/isolation"
	"meow/internal/core/stack/nginx"
	"meow/internal/core/stack/site"
	"meow/internal/core/txn"
)

// The global log format must be loaded before any domain-named vhost.
const probeSnippet = "00!meow-probe-monitor.conf"
const probeURI = "/__meow_probe_blocked.html"
const probePage = `<!doctype html>
<html lang="en"><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<title>Access blocked</title><style>body{font:1rem system-ui;max-width:40rem;margin:5rem auto;padding:0 1.5rem;color:#242424;background:#fafafa}h1{font-size:2rem}p{line-height:1.6}</style>
<main><h1>Access blocked</h1><p>This site has temporarily restricted requests from your connection. If you think this is a mistake, contact the site administrator.</p></main></html>
`

type probeTxnDistro struct{ p probeManager }

func (d probeTxnDistro) NginxFixLabels(ctx context.Context) error {
	if _, err := os.Stat(d.p.path("/run/nginx.pid")); err != nil {
		return nil
	}
	_, err := d.p.run(ctx, "restorecon", "-F", "/run/nginx.pid")
	return err
}
func (d probeTxnDistro) Reload(ctx context.Context, unit string) error {
	_, err := d.p.run(ctx, "systemctl", "reload", unit)
	return err
}

func (d probeTxnDistro) Restart(ctx context.Context, unit string) error {
	_, err := d.p.run(ctx, "systemctl", "restart", unit)
	return err
}

func (probeTxnDistro) PHPFPMBin(string) string     { return "" }
func (probeTxnDistro) PHPFPMService(string) string { return "" }

func (p probeManager) applyProbeNginx(ctx context.Context, s *probeMonitorState) error {
	ctx, unlock, err := p.lock(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	layout := nginx.At(p.Root)
	if s.Config.Mode == "off" {
		if _, err := os.Stat(filepath.Join(layout.VhostDir(), probeSnippet)); errors.Is(err, os.ErrNotExist) {
			return nil
		}
	}
	var steps []txn.Step
	add := func(dir, name, data string) error {
		content := managed + data
		path := filepath.Join(dir, name)
		if info, err := os.Lstat(path); err == nil {
			if !info.Mode().IsRegular() {
				return fmt.Errorf("refusing to replace %s", path)
			}
			old, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			if !strings.HasPrefix(string(old), managed) {
				return fmt.Errorf("refusing to replace unmanaged file %s", path)
			}
			if string(old) == content && info.Mode().Perm() == 0644 {
				return nil
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		steps = append(steps, txn.RootWrite(dir, name, content, 0644))
		return nil
	}
	if s.Config.Mode != "off" {
		logDir := filepath.Dir(p.path(probeLog))
		if err := os.MkdirAll(logDir, 0755); err != nil {
			return err
		}
		fd, err := os.OpenFile(p.path(probeLog), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err == nil {
			_ = fd.Close()
		} else if !errors.Is(err, os.ErrExist) {
			return err
		}
		if info, err := os.Lstat(p.path(probeLog)); err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
			return errors.New("probe access log must be private and regular")
		}
		if p.Family == "rhel" {
			if _, err := p.run(ctx, "restorecon", "-RF", logDir); err != nil {
				return err
			}
		}
	}
	active := s.Config.Mode == "active" && !s.Proxy
	logEnabled := s.Config.Mode != "off"
	var global strings.Builder
	fmt.Fprintf(&global, `map $request_uri $meow_probe_path {
    default "";
    ~^(?<meow_probe_original_path>[^?]+) $meow_probe_original_path;
}
map $uri $meow_probe_response { default false; %s true; }
map $request_uri $meow_probe_logging { default %d; }
geo $realip_remote_addr $meow_probe_address_blocked {
    default 0;
`, probeURI, probeSwitch(logEnabled))
	slices.SortFunc(s.Blocks, func(a, b ProbeBlock) int { return strings.Compare(a.Address, b.Address) })
	if active {
		for _, b := range s.Blocks {
			fmt.Fprintf(&global, "    %s 1;\n", b.Address)
		}
	}
	fmt.Fprintf(&global, `}
map "$meow_probe_address_blocked:$uri" $meow_probe_deny {
    volatile;
    default 0;
    "1:%s" 0;
    ~^1:/\.well-known/acme-challenge/ 0;
    ~^1: 1;
}
log_format meow_probe escape=json '{"time":"$time_iso8601","site":"$server_name","address":"$realip_remote_addr","method":"$request_method","path":"$meow_probe_path","status":$status,"blocked":$meow_probe_response}';
`, probeURI)
	if err := add(layout.VhostDir(), probeSnippet, global.String()); err != nil {
		return err
	}

	s.Uncovered = []string{}
	entries, err := isolation.RegistryAt(p.Root).List()
	if err != nil {
		return err
	}
	for _, e := range entries {
		if e.State != isolation.StateActive {
			continue
		}
		paths, err := isolation.PathsFor(p.Root, e.Domain)
		if err != nil {
			return err
		}
		vhost, err := os.ReadFile(layout.Vhost(e.Domain))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		v := site.Parse(string(vhost))
		if v.UserEdited || !v.Meow || !slices.Contains([]string{"php", "static", "wordpress", "laravel"}, v.Type) || len(v.Names) == 0 || v.Names[0] != e.Domain || !nginx.HasInclude(string(vhost), filepath.Join(paths.NginxConf, "*.conf")) {
			s.Uncovered = append(s.Uncovered, e.Domain)
			if _, err := os.Lstat(filepath.Join(paths.NginxConf, probeSnippet)); err == nil {
				steps = append(steps, txn.RootRemoveIf(paths.NginxConf, probeSnippet, func(data []byte) bool {
					return strings.HasPrefix(string(data), managed)
				}))
			}
			continue
		}
		if s.Config.Mode == "off" {
			continue
		}
		body := fmt.Sprintf(`access_log %s meow_probe buffer=32k flush=5s if=$meow_probe_logging;
error_page 470 =403 %s;
if ($meow_probe_deny) { return 470; }
location = %s {
    internal;
    auth_basic off;
    default_type text/html;
    add_header Cache-Control "no-store" always;
    return 403 %s;
}
`, p.path(probeLog), probeURI, probeURI, "'"+strings.ReplaceAll(probePage, "\n", " ")+"'")
		if err := add(paths.NginxConf, probeSnippet, body); err != nil {
			return err
		}
	}
	tx := txn.New(p.Runner, nil, probeTxnDistro{p}, probeTxnDistro{p}).WithLock(p.Root)
	return tx.Transact(ctx, false, steps, "nginx")
}

func probeSwitch(enabled bool) int {
	if enabled {
		return 1
	}
	return 0
}
