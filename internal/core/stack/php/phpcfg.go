//lint:file-ignore ST1005 error texts are mandated verbatim by the bash oracle (init/modules/php.sh, phpcfg.sh)

package php

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"meow/internal/core/fsx"
	"meow/internal/core/stack/nginx"
	"meow/internal/core/txn"
)

// CfgKeys are the settings 'meow php set' accepts, in display order.
var CfgKeys = strings.Fields("upload_max_filesize post_max_size max_execution_time max_input_time max_input_vars memory_limit max_file_uploads date.timezone display_errors error_reporting session.gc_maxlifetime opcache.enable")

var (
	reSize = regexp.MustCompile(`^[0-9]+[KMG]$`)
	reInt  = regexp.MustCompile(`^[0-9]+$`)
	reTZ   = regexp.MustCompile(`^[A-Za-z_]+(/[A-Za-z0-9_+-]+)*$`)
	// Operators are exactly & | ^. This deliberately differs from bash 3.2
	// (macOS), whose bracket [\&\|^] also accepted a literal backslash; bash 4/5
	// on the Linux targets rejects it, and it would write an invalid ini expression.
	reErr = regexp.MustCompile(`^E_[A-Z_]+([[:space:]]*[&|^][[:space:]]*~?E_[A-Z_]+)*$`)
)

// Valid reports whether value is acceptable for key; unknown keys never are.
func Valid(key, value string) bool {
	switch key {
	case "upload_max_filesize", "post_max_size", "memory_limit":
		return reSize.MatchString(value)
	case "max_execution_time", "max_input_time", "max_input_vars", "max_file_uploads", "session.gc_maxlifetime":
		return reInt.MatchString(value)
	case "display_errors", "opcache.enable":
		return value == "On" || value == "Off"
	case "date.timezone":
		return reTZ.MatchString(value)
	case "error_reporting":
		return reInt.MatchString(value) || reErr.MatchString(value)
	}
	return false
}

// KV is one setting of Show; Value is "(PHP default)" when no layer sets it.
type KV struct{ Key, Value string }

// Cfg edits the user ini layer and mirrors the body-size and timeout limits
// into one nginx snippet that the vhost templates include.
type Cfg struct {
	Ini    Ini
	Layout nginx.Layout // Layout.Dir is final (build it with nginx.At(root)); the zero Layout is /etc/nginx
	Txn    *txn.Txn
}

// Snippet is the path of meow-php.conf, taken from Layout as given.
func (c Cfg) Snippet() string {
	return filepath.FromSlash(c.Layout.PHPSnippet())
}

// Show lists the effective value of every key, in CfgKeys order.
func (c Cfg) Show(ver string) []KV {
	out := make([]KV, 0, len(CfgKeys))
	for _, k := range CfgKeys {
		v := c.Ini.Get(ver, k)
		if v == "" {
			v = "(PHP default)"
		}
		out = append(out, KV{k, v})
	}
	return out
}

// WriteSnippet (re)writes the nginx snippet from the effective post_max_size
// and max_execution_time, falling back to the install defaults.
func (c Cfg) WriteSnippet(ver string) error {
	body := c.Ini.Get(ver, "post_max_size")
	if body == "" {
		body = c.Ini.Default("post_max_size")
	}
	t := c.Ini.Get(ver, "max_execution_time")
	if t == "" {
		t = c.Ini.Default("max_execution_time")
	}
	snip := c.Snippet()
	if err := os.MkdirAll(filepath.Dir(snip), 0o755); err != nil {
		return fmt.Errorf("write nginx snippet: %w", err)
	}
	data := "# managed by meow: follows 'meow php set' (post_max_size, max_execution_time); included by the site vhosts\n" +
		"client_max_body_size " + body + ";\n" +
		"fastcgi_read_timeout " + t + "s;\n"
	if err := fsx.WriteFile(snip, []byte(data), 0o644); err != nil {
		return fmt.Errorf("write nginx snippet: %w", err)
	}
	return nil
}

// EnsureSnippet ensures the nginx PHP snippet exists, writing it from
// defaultPHPVer (or install defaults if empty/unset) when absent.
func (c Cfg) EnsureSnippet(defaultPHPVer string) error {
	if st, err := os.Stat(c.Snippet()); err == nil && st.Mode().IsRegular() {
		return nil
	}
	return c.WriteSnippet(defaultPHPVer)
}

func vhostMeowType(s string) (typ string, ok bool) {
	line1, _, _ := strings.Cut(s, "\n")
	rest, hasPrefix := strings.CutPrefix(line1, "# meow-lemp:")
	if !hasPrefix {
		return "", false
	}
	for _, w := range strings.Fields(rest) {
		if k, val, _ := strings.Cut(w, "="); k == "type" {
			return val, true
		}
	}
	return "", true
}

func vhostHasInclude(s, inc string) bool {
	target := inc + ";"
	for _, line := range strings.Split(s, "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 2 && fields[0] == "include" && fields[1] == target {
			return true
		}
	}
	return false
}

// OldVhosts lists meow-managed PHP vhosts (type php|wordpress|laravel) that do
// not yet include the PHP snippet.
func (c Cfg) OldVhosts() ([]string, error) {
	vhostDir := filepath.FromSlash(c.Layout.VhostDir())
	ents, err := os.ReadDir(vhostDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	snip := c.Snippet()
	var out []string
	for _, e := range ents {
		domain, ok := strings.CutSuffix(e.Name(), ".conf")
		if !ok {
			continue
		}
		p := filepath.Join(vhostDir, e.Name())
		st, err := os.Stat(p)
		if err != nil || !st.Mode().IsRegular() {
			continue
		}
		b, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		s := string(b)
		typ, ours := vhostMeowType(s)
		if !ours {
			continue
		}
		switch typ {
		case "php", "wordpress", "laravel":
		default:
			continue
		}
		if !vhostHasInclude(s, snip) {
			out = append(out, domain)
		}
	}
	sort.Strings(out)
	return out, nil
}

func hasFastcgiTimeoutLine(s string) bool {
	for _, line := range strings.Split(s, "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 2 && fields[0] == "fastcgi_read_timeout" {
			return true
		}
	}
	return false
}

// OldPMA lists snippets/pma*.conf files containing a fastcgi_read_timeout directive.
func (c Cfg) OldPMA() ([]string, error) {
	snipDir := filepath.FromSlash(c.Layout.Snippets())
	ents, err := os.ReadDir(snipDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var out []string
	for _, e := range ents {
		name := e.Name()
		if !strings.HasPrefix(name, "pma") || !strings.HasSuffix(name, ".conf") {
			continue
		}
		p := filepath.Join(snipDir, name)
		st, err := os.Stat(p)
		if err != nil || !st.Mode().IsRegular() {
			continue
		}
		b, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		if hasFastcgiTimeoutLine(string(b)) {
			out = append(out, p)
		}
	}
	sort.Strings(out)
	return out, nil
}

// UpgradeFiles returns the vhost paths for OldVhosts followed by OldPMA paths,
// so Set can snapshot them in Txn.Begin before upgrading.
func (c Cfg) UpgradeFiles() ([]string, error) {
	vhosts, err := c.OldVhosts()
	if err != nil {
		return nil, err
	}
	pmas, err := c.OldPMA()
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(vhosts)+len(pmas))
	for _, d := range vhosts {
		out = append(out, filepath.FromSlash(c.Layout.Vhost(d)))
	}
	out = append(out, pmas...)
	return out, nil
}

// Upgrade migrates pre-snippet PHP vhosts (inserting the snippet include after
// server_name and dropping hardcoded client_max_body_size/fastcgi_read_timeout)
// and strips fastcgi_read_timeout from pma*.conf snippets.
func (c Cfg) Upgrade() error {
	vhosts, err := c.OldVhosts()
	if err != nil {
		return err
	}
	snip := c.Snippet()
	for _, d := range vhosts {
		p := filepath.FromSlash(c.Layout.Vhost(d))
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		s := string(b)
		hasNL := strings.HasSuffix(s, "\n")
		lines := strings.Split(strings.TrimSuffix(s, "\n"), "\n")
		out := make([]string, 0, len(lines)+1)
		done := false
		for _, line := range lines {
			fields := strings.Fields(line)
			if len(fields) > 0 && (fields[0] == "client_max_body_size" || fields[0] == "fastcgi_read_timeout") {
				continue
			}
			out = append(out, line)
			if !done && len(fields) > 0 && fields[0] == "server_name" {
				out = append(out, "    include "+snip+";")
				done = true
			}
		}
		res := strings.Join(out, "\n")
		if hasNL {
			res += "\n"
		}
		if err := fsx.WriteFile(p, []byte(res), 0o644); err != nil {
			return err
		}
	}

	pmas, err := c.OldPMA()
	if err != nil {
		return err
	}
	for _, p := range pmas {
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		s := string(b)
		hasNL := strings.HasSuffix(s, "\n")
		lines := strings.Split(strings.TrimSuffix(s, "\n"), "\n")
		out := make([]string, 0, len(lines))
		for _, line := range lines {
			fields := strings.Fields(line)
			if len(fields) >= 2 && fields[0] == "fastcgi_read_timeout" {
				continue
			}
			out = append(out, line)
		}
		res := strings.Join(out, "\n")
		if hasNL {
			res += "\n"
		}
		if err := fsx.WriteFile(p, []byte(res), 0o644); err != nil {
			return err
		}
	}
	return nil
}

// Set validates every key and value first (nothing is touched when one is
// bad), then in one transaction writes the user layer and, when a limit nginx
// follows changed, the snippet, and commits php-fpm:ver and nginx.
func (c Cfg) Set(ctx context.Context, ver string, kv map[string]string) error {
	if !versionRe.MatchString(ver) {
		return fmt.Errorf("Bad PHP version: %s (expected like 8.3)", ver)
	}
	if len(kv) == 0 {
		return fmt.Errorf("no settings given. Keys: %s", strings.Join(CfgKeys, " "))
	}
	known := map[string]bool{}
	for _, k := range CfgKeys {
		known[k] = true
	}
	var unknown []string
	for k := range kv {
		if !known[k] {
			unknown = append(unknown, k)
		}
	}
	if len(unknown) > 0 {
		sort.Strings(unknown)
		return fmt.Errorf("Unsupported key: %s. Keys: %s", unknown[0], strings.Join(CfgKeys, " "))
	}
	nginxChanged := false
	for _, k := range CfgKeys {
		v, ok := kv[k]
		if !ok {
			continue
		}
		if !Valid(k, v) {
			return fmt.Errorf("Invalid value for %s: '%s'", k, v)
		}
		switch k {
		case "upload_max_filesize", "post_max_size", "max_execution_time":
			nginxChanged = true
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	snip := c.Snippet()
	snap := []string{c.Ini.File(ver, "user"), snip}
	var upgrade []string
	if nginxChanged {
		var err error
		upgrade, err = c.UpgradeFiles()
		if err != nil {
			return fmt.Errorf("list upgrade files: %w", err)
		}
		snap = append(snap, upgrade...)
	}
	if err := c.Txn.Begin(snap...); err != nil {
		return fmt.Errorf("snapshot config: %w", err)
	}
	for _, k := range CfgKeys {
		if v, ok := kv[k]; ok {
			if err := c.Ini.Set(ver, k, v); err != nil {
				return errors.Join(err, c.Txn.Rollback())
			}
		}
	}
	// php-fpm first: a rejected ini must not touch nginx.
	if err := c.Txn.Check(ctx, "php-fpm:"+ver); err != nil {
		return err
	}
	if nginxChanged {
		if err := c.WriteSnippet(ver); err != nil {
			return errors.Join(err, c.Txn.Rollback())
		}
		if len(upgrade) > 0 {
			if err := c.Upgrade(); err != nil {
				return errors.Join(err, c.Txn.Rollback())
			}
		}
		return c.Txn.Commit(ctx, false, "nginx", "php-fpm:"+ver)
	}
	return c.Txn.Commit(ctx, false, "php-fpm:"+ver)
}
