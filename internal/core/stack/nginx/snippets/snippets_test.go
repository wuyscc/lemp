package snippets

import (
	"strings"
	"testing"
)

func TestEveryDefaultRenders(t *testing.T) {
	for _, s := range Catalogue() {
		vars := map[string]string{}
		for _, v := range s.Vars {
			if v.Required {
				vars[v.Name] = "http://127.0.0.1:3000"
			}
		}
		r, err := Render(s.Name, "example.com", vars)
		if err != nil {
			t.Fatalf("%s: %v", s.Name, err)
		}
		if !strings.HasPrefix(r.Server, HeaderPrefix+" "+s.Name+" ") || !Owned(r.Server) {
			t.Errorf("%s: missing header", s.Name)
		}
		if (r.HTTP != "") != s.HTTP {
			t.Errorf("%s: http part mismatch", s.Name)
		}
	}
}

func TestHostileValues(t *testing.T) {
	bad := []string{"a;b", "a}b", "a{b", "a\nb", "a\rb", `a"b`, "a'b", "a b", "a$b", "a\\b", "a`b", "a#b", "a\x00b", "é", strings.Repeat("1", 300)}
	for _, s := range Catalogue() {
		for _, v := range s.Vars {
			if v.Kind == KindEnum {
				continue
			}
			for _, b := range bad {
				if err := v.Validate(b); err == nil {
					t.Errorf("%s.%s accepted %q", s.Name, v.Name, b)
				}
			}
		}
	}
	s, _ := Lookup("security-headers")
	if _, err := s.Resolve(map[string]string{"frame_options": "DENY; return 200"}); err == nil {
		t.Error("enum accepted free text")
	}
}

func TestKinds(t *testing.T) {
	cases := []struct {
		v    Var
		ok   []string
		fail []string
	}{
		{Var{Kind: KindInt, Min: 1, Max: 9}, []string{"1", "9"}, []string{"0", "10", "01", "-1", "x", "1.5"}},
		{Var{Kind: KindBool}, []string{"true", "false"}, []string{"yes", "True", ""}},
		{Var{Kind: KindSize}, []string{"512", "64k", "10m"}, []string{"0", "10g", "k"}},
		{Var{Kind: KindDuration}, []string{"30s", "30d", "1M"}, []string{"30", "0d", "5x", "1d2"}},
		{Var{Kind: KindPath}, []string{"/api/", "/a/b-c/"}, []string{"/", "/api", "api/", "/../", "/a/../", "//", "/a//b/", "/a b/"}},
		{Var{Kind: KindUpstream}, []string{"http://127.0.0.1:3000", "https://app.internal", "http://[::1]:8080"}, []string{"ftp://x", "http://x/path", "http://", "http://x:0", "http://x:99999", "http://a@b", "http://-x.com", "x:3000", "http://x:80:80", "unix:/run/x.sock"}},
		{Var{Kind: KindOrigin}, []string{"*", "https://example.com", "http://localhost:3000"}, []string{"example.com", "https://a.com/", "**", "https://*.a.com"}},
	}
	for _, c := range cases {
		for _, v := range c.ok {
			if err := c.v.Validate(v); err != nil {
				t.Errorf("%s %q rejected: %v", c.v.Kind, v, err)
			}
		}
		for _, v := range c.fail {
			if c.v.Validate(v) == nil {
				t.Errorf("%s %q accepted", c.v.Kind, v)
			}
		}
	}
}

func TestResolve(t *testing.T) {
	s, _ := Lookup("reverse-proxy")
	if _, err := s.Resolve(nil); err == nil || !strings.Contains(err.Error(), "upstream") {
		t.Errorf("required upstream: %v", err)
	}
	if _, err := s.Resolve(map[string]string{"upstream": "http://x:1", "nope": "1"}); err == nil {
		t.Error("unknown variable accepted")
	}
	c, _ := Lookup("cors")
	if _, err := c.Resolve(map[string]string{"credentials": "true"}); err == nil {
		t.Error("credentials with * accepted")
	}
	if _, err := c.Resolve(map[string]string{"credentials": "true", "origin": "https://a.com"}); err != nil {
		t.Error(err)
	}
}

func TestRenderBadInput(t *testing.T) {
	if _, err := Render("nope", "example.com", nil); err == nil {
		t.Error("unknown snippet")
	}
	for _, d := range []string{"", "a/b", "a b", "../x", "a;b", "EXAMPLE.com", "a..b"} {
		if _, err := Render("gzip", d, nil); err == nil {
			t.Errorf("domain %q accepted", d)
		}
	}
}

func TestRateLimitZoneUnique(t *testing.T) {
	a, _ := Render("rate-limit", "a-b.com", nil)
	b, _ := Render("rate-limit", "a.b.com", nil)
	if a.HTTP == b.HTTP {
		t.Error("zone names collide")
	}
}

// serverIfDirectives are the only directives nginx accepts in an `if` at
// server level (ngx_http_rewrite_module; "if in location" allows more).
var serverIfDirectives = map[string]bool{"break": true, "return": true, "rewrite": true, "set": true, "if": true}

// TestServerLevelIfHoldsOnlyRewriteDirectives: a server part is included in
// the server block, so an `if` at its top level is a server-level if. The cors
// snippet once had add_header there, which a real nginx rejects ("add_header"
// directive is not allowed here) while every fake accepted it.
func TestServerLevelIfHoldsOnlyRewriteDirectives(t *testing.T) {
	for _, s := range Catalogue() {
		for _, vars := range variants(s) {
			r, err := Render(s.Name, "example.com", vars)
			if err != nil {
				if s.check != nil { // a cross-field rule may refuse a combination
					continue
				}
				t.Fatalf("%s %v: %v", s.Name, vars, err)
			}
			depth, inIf := 0, false
			for i, line := range strings.Split(r.Server, "\n") {
				f := strings.Fields(line)
				if len(f) == 0 || strings.HasPrefix(f[0], "#") {
					continue
				}
				if inIf && depth == 1 && f[0] != "}" && !serverIfDirectives[f[0]] {
					t.Errorf("%s %v line %d: %q inside a server-level if", s.Name, vars, i+1, f[0])
				}
				if f[0] == "if" && depth == 0 {
					inIf = true
				}
				depth += strings.Count(line, "{") - strings.Count(line, "}")
				if depth == 0 {
					inIf = false
				}
			}
		}
	}
}

// variants are the defaults plus each bool and enum value set on its own, so
// every template branch renders at least once.
func variants(s Snippet) []map[string]string {
	base := map[string]string{}
	for _, v := range s.Vars {
		switch v.Kind {
		case KindUpstream:
			base[v.Name] = "http://127.0.0.1:3000"
		case KindOrigin:
			base[v.Name] = "https://app.example.org"
		}
	}
	out := []map[string]string{base}
	for _, v := range s.Vars {
		var vals []string
		switch v.Kind {
		case KindBool:
			vals = []string{"true", "false"}
		case KindEnum:
			vals = v.Options
		}
		for _, val := range vals {
			m := map[string]string{v.Name: val}
			for k, x := range base {
				if k != v.Name {
					m[k] = x
				}
			}
			out = append(out, m)
		}
	}
	return out
}

func TestFileOwner(t *testing.T) {
	r, err := Render("rate-limit", "a.example.com", nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		base, conf, want string
	}{
		{"a.example.com--rate-limit.conf", r.Server, "a.example.com"},
		{"a.example.com--rate-limit.http.conf", r.HTTP, "a.example.com"},
		{"b.example.com--rate-limit.conf", r.Server, ""}, // name and header disagree
		{"a.example.com--gzip.conf", r.Server, ""},
		{"a.example.com--rate-limit.conf", "limit_req zone=x;\n", ""}, // hand-edited
		{"a.example.com--rate-limit.conf", HeaderPrefix + " rate-limit domain=../x\n", ""},
		{"a.example.com--rate-limit.conf", HeaderPrefix + " rate-limit domain=a.example.com extra\n", ""},
	} {
		if got, ok := FileOwner(c.base, c.conf); got != c.want || ok != (c.want != "") {
			t.Errorf("FileOwner(%q) = %q, %v; want %q", c.base, got, ok, c.want)
		}
	}
}

func TestSiteFile(t *testing.T) {
	for _, c := range []struct {
		domain, base string
		want         bool
	}{
		{"a.b", "a.b--gzip.conf", true},
		{"a.b", "a.b--rate-limit.http.conf", true},
		{"a.b", "a.b--c.d--gzip.conf", false}, // a.b--c.d's
		{"a.b--c.d", "a.b--c.d--gzip.conf", true},
		{"a.b", "a.bc--gzip.conf", false},
		{"a.b", "a.b--gzip.txt", false},
	} {
		if got := SiteFile(c.domain, c.base); got != c.want {
			t.Errorf("SiteFile(%q, %q) = %v", c.domain, c.base, got)
		}
	}
}
