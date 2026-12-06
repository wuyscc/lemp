package php

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func equal(a, b any) bool { return reflect.DeepEqual(a, b) }

const confD = "etc/php/8.3/fpm/conf.d/"

func TestLayerPaths(t *testing.T) {
	e := newEnv(t, false)
	got := []string{e.ini.File("8.3", "tuning"), e.ini.File("8.3", "install"), e.ini.File("8.3", "user")}
	want := []string{e.path(confD + "98-lemp-tuning.ini"), e.path(confD + "99-lemp.ini"), e.path(confD + "99-meow-user.ini")}
	eq(t, "layer paths", got, want)
	eq(t, "unknown layer", e.ini.File("8.3", "x"), "")
}

func TestDefaults(t *testing.T) {
	e := newEnv(t, false)
	eq(t, "default post_max_size", e.ini.Default("post_max_size"), "72M")
	eq(t, "default unknown key", e.ini.Default("max_input_vars"), "")
	eq(t, "nothing set yet", e.ini.Get("8.3", "post_max_size"), "")
}

func TestIniLayers(t *testing.T) {
	e := newEnv(t, false)
	if err := e.ini.WriteInstall("8.3"); err != nil {
		t.Fatal(err)
	}
	eq(t, "install layer", e.read(t, confD+"99-lemp.ini"), "; managed by lemp\nupload_max_filesize = 64M\npost_max_size = 72M\nmax_execution_time = 60\nmax_input_time = 60\nmemory_limit = 256M\n")
	eq(t, "get falls back to install", e.ini.Get("8.3", "memory_limit"), "256M")
	eq(t, "unset key is empty", e.ini.Get("8.3", "max_input_vars"), "")
	eq(t, "versions are separate", e.ini.Get("8.2", "memory_limit"), "")

	must(t, e.ini.Set("8.3", "memory_limit", "1G"))
	first := e.read(t, confD+"99-meow-user.ini")
	eq(t, "user layer bytes", first, "; managed by meow: 'meow php set' edits this file; it loads after the tuned ini\nmemory_limit = 1G\n")
	eq(t, "user wins", e.ini.Get("8.3", "memory_limit"), "1G")
	eq(t, "install untouched", e.read(t, confD+"99-lemp.ini")[len("; managed by lemp\nupload_max_filesize = 64M\npost_max_size = 72M\nmax_execution_time = 60\nmax_input_time = 60\n"):], "memory_limit = 256M\n")
	must(t, e.ini.Set("8.3", "date.timezone", "Europe/Berlin"))
	must(t, e.ini.Set("8.3", "memory_limit", "2G"))
	eq(t, "replaced not duplicated", e.read(t, confD+"99-meow-user.ini"), "; managed by meow: 'meow php set' edits this file; it loads after the tuned ini\nmemory_limit = 2G\ndate.timezone = Europe/Berlin\n")
	eq(t, "dotted key", e.ini.Get("8.3", "date.timezone"), "Europe/Berlin")
	before := e.read(t, confD+"99-meow-user.ini")
	must(t, e.ini.Set("8.3", "memory_limit", "2G"))
	eq(t, "idempotent", e.read(t, confD+"99-meow-user.ini"), before)

	e.write(t, confD+"98-lemp-tuning.ini", "display_errors=Off\nmemory_limit=64M\n", 0o644)
	eq(t, "get reads the tuning layer", e.ini.Get("8.3", "display_errors"), "Off")
	eq(t, "install layer beats tuning", e.ini.Get("8.3", "post_max_size"), "72M")
	eq(t, "user beats tuning", e.ini.Get("8.3", "memory_limit"), "2G")
}

func TestGetSkipsEmptyValueAndSpaces(t *testing.T) {
	e := newEnv(t, false)
	e.write(t, confD+"99-meow-user.ini", "memory_limit =\n", 0o644)
	e.write(t, confD+"99-lemp.ini", "memory_limit\t=  \t128M \n;memory_limit = 1\n", 0o644)
	eq(t, "empty falls through, blanks trimmed", e.ini.Get("8.3", "memory_limit"), "128M ")
}

func TestSetKeyPool(t *testing.T) {
	e := newEnv(t, false)
	p := e.write(t, "www.conf", "[www]\n; pm.max_children - the maximum number of children\npm = dynamic\npm.max_children = 5\n;pm.max_requests = 500\n;pm.max_requests = 9\n", 0o640)
	for _, kv := range [][2]string{{"pm", "ondemand"}, {"pm.max_children", "12"}, {"pm.max_requests", "800"}, {"catch_workers_output", "yes"}} {
		must(t, SetKey(p, kv[0], kv[1]))
	}
	eq(t, "pool edited", e.read(t, "www.conf"), "[www]\n; pm.max_children - the maximum number of children\npm = ondemand\npm.max_children = 12\npm.max_requests = 800\n;pm.max_requests = 9\ncatch_workers_output = yes\n")
	st, _ := os.Stat(p)
	eq(t, "mode kept", st.Mode().Perm(), os.FileMode(0o640))
}

func TestSetKeyOddInput(t *testing.T) {
	e := newEnv(t, false)
	p := e.write(t, "a.ini", "  ;  x  =  1\ny=2", 0o600) // spaces around =, commented, no trailing newline
	must(t, SetKey(p, "x", "9"))
	eq(t, "commented key with spaces", e.read(t, "a.ini"), "x = 9\ny=2\n")
	must(t, SetKey(p, "y", "3"))
	eq(t, "no-space key", e.read(t, "a.ini"), "x = 9\ny = 3\n")
	q := e.write(t, "b.ini", "no newline", 0o644)
	must(t, SetKey(q, "k", "v"))
	eq(t, "append after unterminated line", e.read(t, "b.ini"), "no newline\nk = v\n")
	eq(t, "missing file errors", SetKey(e.path("nope.ini"), "k", "v") != nil, true)
	st, _ := os.Stat(p)
	eq(t, "mode 600 kept", st.Mode().Perm(), os.FileMode(0o600))
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestSetKeySpecialChars(t *testing.T) {
	e := newEnv(t, false)
	p := e.write(t, "s.ini", "date.timezone = UTC\ndateXtimezone = keep\na+b = 0\naab = keep\n", 0o644)
	must(t, SetKey(p, "date.timezone", `a&b\1|c/d'e`))
	must(t, SetKey(p, "a+b", `\0 & $1 ${x}`))
	eq(t, "bytes", e.read(t, "s.ini"), "date.timezone = a&b\\1|c/d'e\ndateXtimezone = keep\na+b = \\0 & $1 ${x}\naab = keep\n")
	must(t, SetKey(p, "new.key", `x\&y`))
	eq(t, "appended", e.read(t, "s.ini")[len(e.read(t, "s.ini"))-len("new.key = x\\&y\n"):], "new.key = x\\&y\n")
}

func TestWriteAtomicExported(t *testing.T) {
	p := filepath.Join(t.TempDir(), "x.conf")
	if err := WriteAtomic(p, []byte("a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := WriteAtomic(p, []byte("b\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(p)
	st, _ := os.Stat(p)
	if string(b) != "b\n" || st.Mode().Perm() != 0o600 {
		t.Fatalf("got %q %v", b, st.Mode())
	}
}
