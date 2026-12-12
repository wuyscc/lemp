package helper

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"meow/internal/core/isolation"
	"meow/internal/core/stack/nginx/snippets"
	"meow/internal/core/stack/site"
	"meow/internal/panel/helper/rpc"
)

// snippetVars are non-default values that exercise the branches of a template.
var snippetVars = map[string]map[string]string{
	"wordpress-hardening": {"block_xmlrpc": "true"},
	"security-headers":    {"hsts": "true", "hsts_subdomains": "true", "frame_options": "DENY"},
	"reverse-proxy":       {"upstream": "http://127.0.0.1:3000", "websocket": "true"},
	"cors":                {"origin": "https://app.example.org", "credentials": "true"},
	"rate-limit":          {"rate": "30", "per": "m", "burst": "0"},
	"www-redirect":        {"direction": "to-www", "code": "308"},
	"deny-dotfiles":       {"allow_well_known": "false"},
}

func TestSnippetsGolden(t *testing.T) {
	for layout, envFile := range map[string]string{"debian": "env.json", "rhel": "env-rhel.json"} {
		t.Run(layout, func(t *testing.T) {
			s := layoutServer(t, envFile)
			for _, sn := range snippets.Catalogue() {
				vars := map[string]string{}
				if sn.Name == "reverse-proxy" {
					vars["upstream"] = "http://127.0.0.1:3000"
				}
				for _, c := range []struct {
					tag  string
					vars map[string]string
				}{{"", vars}, {"-custom", snippetVars[sn.Name]}} {
					if c.tag != "" && c.vars == nil {
						continue
					}
					p, err := s.planSnippet(rpc.NginxSnippetArgs{Domain: "example.com", Name: sn.Name, Vars: c.vars})
					if err != nil {
						t.Fatalf("%s: %v", sn.Name, err)
					}
					for _, f := range p.files {
						golden(t, layout+"/snippet-"+strings.TrimPrefix(f.Name, "snippets/example.com--")+c.tag+".txt", f.Content)
					}
				}
			}
		})
	}
}

func TestVhostSnippetIncludesGolden(t *testing.T) {
	for layout, envFile := range map[string]string{"debian": "env.json", "rhel": "env-rhel.json"} {
		t.Run(layout, func(t *testing.T) {
			s := layoutServer(t, envFile)
			e := isolation.Entry{Domain: "example.com", ID: "00112233", User: "s_example_com"}
			p, _ := isolation.PathsFor("", "example.com")
			v, err := s.renderVhost(rpc.VhostArgs{Domain: "example.com", PHP: "8.3", Root: "public",
				Snippets: []string{"security-headers", "rate-limit", "gzip"}}, "example.com", site.Vhost{}, "", &s.cfg.PHP[0], e, p)
			if err != nil {
				t.Fatal(err)
			}
			golden(t, layout+"/vhost-snippets.conf", v)
		})
	}
}

func TestVhostWithoutSnippetsUnchanged(t *testing.T) {
	s := layoutServer(t, "env.json")
	e := isolation.Entry{Domain: "example.com", ID: "00112233", User: "s_example_com"}
	p, _ := isolation.PathsFor("", "example.com")
	a, _ := s.renderVhost(rpc.VhostArgs{Domain: "example.com", PHP: "8.3"}, "example.com", site.Vhost{}, "", &s.cfg.PHP[0], e, p)
	b, _ := s.renderVhost(rpc.VhostArgs{Domain: "example.com", PHP: "8.3", Snippets: []string{}}, "example.com", site.Vhost{}, "", &s.cfg.PHP[0], e, p)
	if a != b || strings.Contains(a, "snippets/example.com--") {
		t.Fatal("empty snippet list changed the vhost")
	}
}

func TestWriteVhostRejectsUnknownSnippet(t *testing.T) {
	f := newSiteFix(t)
	for _, n := range [][]string{{"nope"}, {"../x"}, {"gzip", "gzip"}} {
		wantCode(t, do(f.s, rpc.ActionNginxWriteVhost, rpc.VhostArgs{Domain: "example.com", Snippets: n}), rpc.CodeInvalidArgs)
	}
}

func snip(name string, vars map[string]string) rpc.NginxSnippetArgs {
	return rpc.NginxSnippetArgs{Domain: "example.com", Name: name, Vars: vars}
}

func TestSnippetList(t *testing.T) {
	f := newSiteFix(t)
	os.MkdirAll(filepath.Join(f.nginx, "snippets"), 0o755)
	p, _ := f.s.planSnippet(snip("gzip", nil))
	os.WriteFile(filepath.Join(f.nginx, p.files[0].Name), []byte(p.files[0].Content), 0o644)
	r := do(f.s, rpc.ActionNginxSnippetList, rpc.NginxSnippetListArgs{Domain: "example.com"})
	wantCode(t, r, "")
	res := decode[rpc.NginxSnippetListResult](t, r)
	if len(res.Snippets) != len(snippets.Catalogue()) {
		t.Fatalf("catalogue size %d", len(res.Snippets))
	}
	for _, sn := range res.Snippets {
		if sn.Applied != (sn.Name == "gzip") {
			t.Errorf("%s applied=%v", sn.Name, sn.Applied)
		}
	}
	wantCode(t, do(f.s, rpc.ActionNginxSnippetList, rpc.NginxSnippetListArgs{Domain: "../x"}), rpc.CodeInvalidArgs)
}

func TestSnippetPreviewWritesNothing(t *testing.T) {
	f := newSiteFix(t)
	r := do(f.s, rpc.ActionNginxSnippetPreview, snip("security-headers", map[string]string{"hsts": "true"}))
	wantCode(t, r, "")
	res := decode[rpc.NginxSnippetResult](t, r)
	if len(res.Files) != 1 || !strings.Contains(res.Files[0].Content, "Strict-Transport-Security") || res.Vars["hsts_max_age"] != "15552000" {
		t.Fatalf("%+v", res)
	}
	if n, rest := stagedCalls(f); n != 1 || len(rest) != 0 {
		t.Fatalf("preview must only stage: %v", f.fx.calls)
	}
	if _, err := os.Stat(filepath.Join(f.nginx, "snippets")); err == nil {
		t.Fatal("preview created the snippets dir")
	}

	failStage(f, "nginx: [emerg] nope")
	wantCode(t, do(f.s, rpc.ActionNginxSnippetPreview, snip("gzip", nil)), rpc.CodeNginxTestFailed)
}

func TestSnippetHostileInput(t *testing.T) {
	f := newSiteFix(t)
	for _, a := range []rpc.NginxSnippetArgs{
		snip("gzip", map[string]string{"level": "5; return 200"}),
		snip("gzip", map[string]string{"level": "5\n}"}),
		snip("gzip", map[string]string{"unknown": "1"}),
		snip("reverse-proxy", map[string]string{"upstream": "http://x; } server {"}),
		snip("reverse-proxy", nil),
		snip("cors", map[string]string{"origin": "*\"; add_header X 1"}),
		snip("nope", nil),
		{Domain: "../etc", Name: "gzip"},
		{Domain: "a b.com", Name: "gzip"},
		snip("../gzip", nil),
	} {
		for _, act := range []string{rpc.ActionNginxSnippetPreview, rpc.ActionNginxSnippetApply} {
			wantCode(t, do(f.s, act, a), rpc.CodeInvalidArgs)
		}
	}
	if len(f.fx.calls) != 0 {
		t.Fatalf("nginx ran for invalid input: %v", f.fx.calls)
	}
}

func TestSnippetApplyWritesAndReloads(t *testing.T) {
	f := newSiteFix(t)
	r := do(f.s, rpc.ActionNginxSnippetApply, snip("rate-limit", map[string]string{"rate": "5"}))
	wantCode(t, r, "")
	res := decode[rpc.NginxSnippetResult](t, r)
	if len(res.Files) != 2 || res.Vars["rate"] != "5" {
		t.Fatalf("%+v", res)
	}
	for _, fl := range res.Files {
		assertFile(t, filepath.Join(f.nginx, fl.Name), fl.Content, 0o644)
	}
	if n, rest := stagedCalls(f); n != 1 || !equalCalls(rest, nginxOK) {
		t.Fatalf("calls: %v", f.fx.calls)
	}
	// Both parts were staged with a throwaway vhost, never written live.
	if _, err := os.Stat(filepath.Join(f.nginx, snippetTestFile)); err == nil {
		t.Fatal("test vhost leaked into the live tree")
	}
	// The snippet shows as its own state in the file list.
	l := decode[rpc.NginxFileListResult](t, do(f.s, rpc.ActionNginxFileList, struct{}{}))
	if len(l.Files) != 2 || l.Files[0].State != "snippet" {
		t.Fatalf("%+v", l.Files)
	}
}

func equalCalls(a, b []call) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if strings.Join(a[i], " ") != strings.Join(b[i], " ") {
			return false
		}
	}
	return true
}

func TestSnippetApplyRollsBack(t *testing.T) {
	f := newSiteFix(t)
	wantCode(t, do(f.s, rpc.ActionNginxSnippetApply, snip("rate-limit", map[string]string{"rate": "5"})), "")
	file := filepath.Join(f.nginx, "snippets", "example.com--rate-limit.conf")
	httpFile := filepath.Join(f.nginx, "snippets", "example.com--rate-limit.http.conf")
	oldA, oldB := readOr(file, ""), readOr(httpFile, "")

	// Staged test fails: nothing changes, live nginx is not run.
	f.fx.calls = nil
	failStage(f, "nginx: [emerg] bad")
	wantCode(t, do(f.s, rpc.ActionNginxSnippetApply, snip("rate-limit", map[string]string{"rate": "9"})), rpc.CodeNginxTestFailed)
	assertFile(t, file, oldA, 0o644)
	assertFile(t, httpFile, oldB, 0o644)
	if _, rest := stagedCalls(f); len(rest) != 0 {
		t.Fatalf("live nginx ran: %v", f.fx.calls)
	}

	// Live test fails after the writes: both files are restored, no reload.
	f.fx.on = nil
	f.fx.calls = nil
	f.fx.fail["nginx -t"] = errors.New("exit status 1")
	wantCode(t, do(f.s, rpc.ActionNginxSnippetApply, snip("rate-limit", map[string]string{"rate": "9"})), rpc.CodeNginxTestFailed)
	assertFile(t, file, oldA, 0o644)
	assertFile(t, httpFile, oldB, 0o644)
	for _, c := range f.fx.calls {
		if c[0] == "systemctl" {
			t.Fatalf("reloaded: %v", f.fx.calls)
		}
	}

	// A first-time apply that fails leaves no file behind.
	g := newSiteFix(t)
	g.fx.fail["nginx -t"] = errors.New("exit status 1")
	wantCode(t, do(g.s, rpc.ActionNginxSnippetApply, snip("gzip", nil)), rpc.CodeNginxTestFailed)
	if _, err := os.Stat(filepath.Join(g.nginx, "snippets", "example.com--gzip.conf")); err == nil {
		t.Fatal("file left after rollback")
	}
}

func TestSnippetApplyRefusesHandEditedFile(t *testing.T) {
	f := newSiteFix(t)
	os.MkdirAll(filepath.Join(f.nginx, "snippets"), 0o755)
	file := filepath.Join(f.nginx, "snippets", "example.com--gzip.conf")
	os.WriteFile(file, []byte("gzip off;\n"), 0o644)
	wantCode(t, do(f.s, rpc.ActionNginxSnippetApply, snip("gzip", nil)), rpc.CodeConflict)
	wantCode(t, do(f.s, rpc.ActionNginxSnippetRemove, snip("gzip", nil)), rpc.CodeConflict)
	assertFile(t, file, "gzip off;\n", 0o644)

	a := snip("gzip", nil)
	a.Reset = true
	wantCode(t, do(f.s, rpc.ActionNginxSnippetApply, a), "")
	if !snippets.Owned(readOr(file, "")) {
		t.Fatal("reset did not rewrite the file")
	}
}

func TestSnippetStagedWithLiveVhost(t *testing.T) {
	f := newSiteFix(t)
	p, _ := f.s.planSnippet(snip("gzip", nil))
	inc := f.s.snippetPath(p.files[0].Name)
	os.WriteFile(filepath.Join(f.nginx, "example.com.conf"), []byte("server { include "+inc+"; }\n"), 0o644)
	var staged string
	f.fx.on = func(c call) ([]byte, error, bool) {
		if len(c) == 4 && c[2] == "-c" {
			b, _ := os.ReadFile(filepath.Join(filepath.Dir(c[3]), "conf.d", snippetTestFile))
			staged = string(b)
		}
		return nil, nil, false
	}
	wantCode(t, do(f.s, rpc.ActionNginxSnippetPreview, snip("gzip", nil)), "")
	if staged != "" {
		t.Fatal("throwaway vhost used although the live vhost includes the snippet")
	}
}

func TestSnippetRemove(t *testing.T) {
	f := newSiteFix(t)
	wantCode(t, do(f.s, rpc.ActionNginxSnippetApply, snip("rate-limit", nil)), "")
	file := filepath.Join(f.nginx, "snippets", "example.com--rate-limit.conf")
	httpFile := filepath.Join(f.nginx, "snippets", "example.com--rate-limit.http.conf")
	before := readOr(file, "")

	// nginx rejects the result (a vhost still includes it): restored.
	f.fx.fail["nginx -t"] = errors.New("exit status 1")
	wantCode(t, do(f.s, rpc.ActionNginxSnippetRemove, snip("rate-limit", nil)), rpc.CodeNginxTestFailed)
	assertFile(t, file, before, 0o644)
	if readOr(httpFile, "") == "" {
		t.Fatal("http part lost on rollback")
	}

	delete(f.fx.fail, "nginx -t")
	f.fx.calls = nil
	wantCode(t, do(f.s, rpc.ActionNginxSnippetRemove, snip("rate-limit", nil)), "")
	for _, p := range []string{file, httpFile} {
		if _, err := os.Stat(p); err == nil {
			t.Fatalf("%s still there", p)
		}
	}
	if !equalCalls(f.fx.calls, nginxOK) {
		t.Fatalf("calls: %v", f.fx.calls)
	}

	// Removing what is not there is a no-op: no nginx run.
	f.fx.calls = nil
	wantCode(t, do(f.s, rpc.ActionNginxSnippetRemove, snip("rate-limit", nil)), "")
	if len(f.fx.calls) != 0 {
		t.Fatalf("calls: %v", f.fx.calls)
	}
}
