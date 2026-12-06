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

	"meow/internal/core/distro"
	"meow/internal/core/fsx"
	"meow/internal/core/stack/nginx"
	"meow/internal/core/svc"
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
	Layout nginx.Layout // Layout.Dir is used as given; with the zero Layout, Root prefixes /etc/nginx
	Txn    *txn.Txn
	D      distro.Distro
	S      svc.Manager
	Root   string
}

// Snippet is the path of meow-php.conf. Root is applied only when Layout.Dir
// is empty; a non-empty Layout.Dir is taken as already final (nginx.Layout convention).
func (c Cfg) Snippet() string {
	dir := c.Layout.Snippets()
	if c.Layout.Dir == "" {
		dir = filepath.Join(c.Root, dir)
	}
	return filepath.Join(dir, "meow-php.conf")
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
		return fmt.Errorf("Unsupported key: %s. Keys: %s", strings.Join(unknown, ", "), strings.Join(CfgKeys, " "))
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
	if err := c.Txn.Begin(c.Ini.File(ver, "user"), snip); err != nil {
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
		return c.Txn.Commit(ctx, false, "nginx", "php-fpm:"+ver)
	}
	return c.Txn.Commit(ctx, false, "php-fpm:"+ver)
}
