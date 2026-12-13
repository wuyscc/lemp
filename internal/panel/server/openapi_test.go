package server

import (
	"encoding/json"
	"regexp"
	"sort"
	"strings"
	"testing"
)

var (
	paramRe     = regexp.MustCompile(`:([A-Za-z0-9_]+)`)
	specParamRe = regexp.MustCompile(`\{([A-Za-z0-9_]+)\}`)
)

func loadSpec(t *testing.T) map[string]any {
	t.Helper()
	var doc map[string]any
	if err := json.Unmarshal(openapiSpec, &doc); err != nil {
		t.Fatalf("openapi.json does not parse: %v", err)
	}
	return doc
}

// TestOpenAPIMatchesRoutes fails if an /api/v1 route is not in the spec or the spec lists an operation without a route.
func TestOpenAPIMatchesRoutes(t *testing.T) {
	doc := loadSpec(t)
	spec := map[string]bool{}
	for p, item := range doc["paths"].(map[string]any) {
		for m := range item.(map[string]any) {
			spec[strings.ToUpper(m)+" "+p] = true
		}
	}
	routes := map[string]bool{}
	for _, r := range newApp(t).GetRoutes(true) { // true: skip middleware
		if r.Method == "HEAD" || r.Method == "OPTIONS" || !strings.HasPrefix(r.Path, "/api/v1/") {
			continue
		}
		routes[r.Method+" "+paramRe.ReplaceAllString(strings.TrimPrefix(r.Path, "/api/v1"), "{$1}")] = true
	}
	if len(routes) < 50 {
		t.Fatalf("only %d routes found; route walking is broken", len(routes))
	}
	var missing, extra []string
	for k := range routes {
		if !spec[k] {
			missing = append(missing, k)
		}
	}
	for k := range spec {
		if !routes[k] {
			extra = append(extra, k)
		}
	}
	sort.Strings(missing)
	sort.Strings(extra)
	if len(missing) > 0 {
		t.Errorf("routes missing from openapi.json:\n  %s", strings.Join(missing, "\n  "))
	}
	if len(extra) > 0 {
		t.Errorf("openapi.json operations without a route:\n  %s", strings.Join(extra, "\n  "))
	}
}

// TestOpenAPIRefsResolve checks that the document parses and every $ref points at an existing node.
func TestOpenAPIRefsResolve(t *testing.T) {
	doc := loadSpec(t)
	if v, _ := doc["openapi"].(string); !strings.HasPrefix(v, "3.1") {
		t.Errorf("openapi version = %q, want 3.1.x", v)
	}
	var walk func(path string, n any)
	walk = func(path string, n any) {
		switch v := n.(type) {
		case map[string]any:
			if ref, ok := v["$ref"].(string); ok {
				if !strings.HasPrefix(ref, "#/") {
					t.Errorf("%s: external $ref %q", path, ref)
					return
				}
				var cur any = doc
				for _, seg := range strings.Split(ref[2:], "/") {
					m, ok := cur.(map[string]any)
					if !ok || m[seg] == nil {
						t.Errorf("%s: unresolved $ref %q", path, ref)
						return
					}
					cur = m[seg]
				}
			}
			for k, c := range v {
				walk(path+"/"+k, c)
			}
		case []any:
			for i, c := range v {
				walk(path+"/"+string(rune('0'+i%10)), c)
			}
		}
	}
	walk("#", doc)
}

func TestOpenAPIServed(t *testing.T) {
	se := newSiteEnv(t)
	code, out := se.req(t, "GET", "/api/v1/openapi.json", nil)
	if code != 200 || out["openapi"] != "3.1.0" {
		t.Fatalf("code %d, openapi %v", code, out["openapi"])
	}
}

// TestOpenAPISecurityMatchesAccess checks the spec's security annotations
// against routeTable both ways: an operation with "security: []" is exactly a
// public route, and an operation limited to the session cookie is exactly a
// session route. Every other operation keeps the document-wide
// cookie-or-bearer default and has no security of its own.
func TestOpenAPISecurityMatchesAccess(t *testing.T) {
	doc := loadSpec(t)
	seen := 0
	for p, item := range doc["paths"].(map[string]any) {
		for m, op := range item.(map[string]any) {
			key := strings.ToUpper(m) + " /api/v1" + specParamRe.ReplaceAllString(p, ":$1")
			rt, ok := routeTable[key]
			if !ok {
				continue // TestOpenAPIMatchesRoutes reports it
			}
			seen++
			sec, annotated := op.(map[string]any)["security"].([]any)
			open := annotated && len(sec) == 0
			cookieOnly := false
			if annotated && len(sec) == 1 {
				only, _ := sec[0].(map[string]any)
				_, cookie := only["cookieAuth"]
				cookieOnly = cookie && len(only) == 1
			}
			if annotated && !open && !cookieOnly {
				t.Errorf("%s: spec security %v is neither public ([]) nor cookie-only", key, sec)
			}
			if open != (rt.access&public != 0) {
				t.Errorf("%s: spec security %v, access %v; public routes and only they have security: []", key, sec, rt.access)
			}
			if cookieOnly != (rt.access&session != 0) {
				t.Errorf("%s: spec security %v, access %v; session routes and only they are cookie-only", key, sec, rt.access)
			}
		}
	}
	if seen < 50 {
		t.Fatalf("only %d operations matched routeTable; the key mapping is broken", seen)
	}
}
