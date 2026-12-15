package server

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"meow/internal/panel/certtest"
	"meow/internal/panel/helper/rpc"
)

func certSite(t *testing.T, se *siteEnv, domain string) {
	t.Helper()
	s := site(domain)
	delete(s, "basic_auth")
	if code, out := se.req(t, "POST", "/api/v1/sites", s); code != 201 {
		t.Fatalf("site %s: %d %v", domain, code, out)
	}
}

func rowsOf(out map[string]any) []map[string]any {
	var rows []map[string]any
	for _, r := range out["data"].([]any) {
		rows = append(rows, r.(map[string]any))
	}
	return rows
}

func TestCertsRequireAuth(t *testing.T) {
	se := newSiteEnv(t)
	for _, r := range [][2]string{{"GET", "/api/v1/certificates"}, {"POST", "/api/v1/certificates"},
		{"POST", "/api/v1/certificates/upload"}, {"POST", "/api/v1/certificates/example.com/renew"}, {"DELETE", "/api/v1/certificates/example.com"}} {
		if res, _ := do(t, se.app, r[0], r[1], "{}", "", true); res.StatusCode != 401 {
			t.Errorf("%v: %d", r, res.StatusCode)
		}
	}
	if len(se.h.calls) != 0 {
		t.Fatal(se.h.calls)
	}
}

func TestCertIssueRenewListDelete(t *testing.T) {
	se := newSiteEnv(t)
	certSite(t, se, "example.com")
	code, out := se.req(t, "POST", "/api/v1/certificates", map[string]any{"domain": "example.com", "email": "ops@example.com"})
	if code != 201 {
		t.Fatalf("issue %d %v", code, out)
	}
	if want := []string{rpc.ActionCertIssue}; !reflect.DeepEqual(se.h.calls, want) {
		t.Fatalf("calls %v", se.h.calls)
	}
	d := out["data"].(map[string]any)
	if d["domain"] != "example.com" || d["source"] != "acme" || d["status"] != "valid" || d["days_left"].(float64) < 89 {
		t.Fatalf("cert %v", d)
	}
	if strings.Contains(fmt.Sprint(out), "PRIVATE") {
		t.Fatal("key leaked")
	}
	if se.acme.Calls[0] != "example.com ops@example.com" {
		t.Fatalf("acme %v", se.acme.Calls)
	}
	code, out = se.req(t, "POST", "/api/v1/certificates/example.com/renew", nil)
	if code != 200 || out["data"].(map[string]any)["source"] != "acme" || len(se.acme.Calls) != 2 {
		t.Fatalf("renew %d %v", code, out)
	}
	code, out = se.req(t, "GET", "/api/v1/certificates", nil)
	if rows := rowsOf(out); code != 200 || len(rows) != 1 || out["meta"].(map[string]any)["total"] != 1.0 {
		t.Fatalf("list %d %v", code, out)
	}
	// SSL not enabled by the helper here, so delete succeeds.
	if code, out = se.req(t, "DELETE", "/api/v1/certificates/example.com", nil); code != 200 {
		t.Fatalf("delete %d %v", code, out)
	}
	if _, out = se.req(t, "GET", "/api/v1/certificates", nil); len(rowsOf(out)) != 0 {
		t.Fatalf("still listed %v", out)
	}
}

func TestCertIssueErrors(t *testing.T) {
	se := newSiteEnv(t)
	certSite(t, se, "example.com")
	for _, b := range []map[string]any{
		{"domain": "Bad.com", "email": "a@example.com"},
		{"domain": "example.com", "email": "nope"},
		{"domain": "example.com", "email": ""},
		{"domain": "", "email": "a@example.com"},
	} {
		if code, out := se.req(t, "POST", "/api/v1/certificates", b); code != 422 {
			t.Errorf("%v: %d %v", b, code, out)
		}
	}
	if len(se.h.calls) != 0 {
		t.Fatalf("helper called: %v", se.h.calls)
	}
	body := map[string]any{"domain": "example.com", "email": "a@example.com"}
	cases := []struct {
		out    string
		err    error
		status int
		code   string
	}{
		{certtest.OutRateLimited, errors.New("exit status 1"), 429, "acme_failed"},
		{certtest.OutUnauthorized, errors.New("exit status 1"), 422, "acme_failed"},
		{"boom /etc/secret", errors.New("exit status 1"), 502, "acme_failed"},
		{"", exec.ErrNotFound, 422, "certbot_missing"},
	}
	for _, c := range cases {
		se.acme.Err, se.acme.Out = c.err, c.out
		code, out := se.req(t, "POST", "/api/v1/certificates", body)
		ec, msg, _ := errOf(out)
		if code != c.status || ec != c.code || strings.Contains(msg, "boom") || strings.Contains(msg, "secret") {
			t.Errorf("%v: %d %v", c.err, code, out)
		}
	}
	se.acme.Err, se.acme.Out = nil, ""
	// No vhost for the domain: rejected by the rpc.
	code, out := se.req(t, "POST", "/api/v1/certificates", map[string]any{"domain": "nosite.com", "email": "a@example.com"})
	if c, _, _ := errOf(out); code != 422 || c != "no_site" {
		t.Fatalf("no site: %d %v", code, out)
	}
	// Renew with nothing installed.
	if code, _ = se.req(t, "POST", "/api/v1/certificates/example.com/renew", nil); code != 404 {
		t.Fatalf("renew none: %d", code)
	}
	if code, _ = se.req(t, "POST", "/api/v1/certificates/BAD/renew", nil); code != 404 {
		t.Fatalf("bad domain: %d", code)
	}
}

func TestCertUpload(t *testing.T) {
	se := newSiteEnv(t)
	certSite(t, se, "example.com")
	chain, key := certtest.Pair("example.com")
	code, out := se.req(t, "POST", "/api/v1/certificates/upload", map[string]any{"domain": "example.com", "cert": chain, "key": key})
	if code != 201 {
		t.Fatalf("upload %d %v", code, out)
	}
	if d := out["data"].(map[string]any); d["source"] != "custom" || d["status"] != "valid" {
		t.Fatalf("%v", d)
	}
	// custom certs are never renewed
	if code, out = se.req(t, "POST", "/api/v1/certificates/example.com/renew", nil); code != 422 {
		t.Fatalf("renew custom %d %v", code, out)
	}
	if c, _, _ := errOf(out); c != "not_acme" {
		t.Fatalf("%v", out)
	}

	other, otherKey := certtest.Pair("example.com")
	_ = other
	for _, c := range []struct{ cert, key, field string }{
		{"junk", key, "cert"},
		{chain, otherKey, "key"},
		{chain, "junk", "key"},
	} {
		se.h.calls = nil
		code, out := se.req(t, "POST", "/api/v1/certificates/upload", map[string]any{"domain": "example.com", "cert": c.cert, "key": c.key})
		if _, _, f := errOf(out); code != 422 || f[c.field] == "" {
			t.Errorf("%s: %d %v", c.field, code, out)
		}
		if !reflect.DeepEqual(se.h.calls, []string{rpc.ActionCertUpload}) {
			t.Errorf("unexpected helper calls for invalid upload: %v", se.h.calls)
		}
	}
	// Missing fields.
	if code, _ := se.req(t, "POST", "/api/v1/certificates/upload", map[string]any{"domain": "example.com"}); code != 422 {
		t.Fatalf("empty %d", code)
	}
	// Helper-side rejection is mapped to field errors too.
	se.h.fail[rpc.ActionCertUpload] = &rpc.Error{Code: rpc.CodeCertInvalid, Field: "key", Message: "does not match the certificate"}
	code, out = se.req(t, "POST", "/api/v1/certificates/upload", map[string]any{"domain": "example.com", "cert": chain, "key": key})
	if _, _, f := errOf(out); code != 422 || f["key"] != "does not match the certificate" {
		t.Fatalf("%d %v", code, out)
	}
}

func TestCertListQuery(t *testing.T) {
	se := newSiteEnv(t)
	for _, d := range []string{"a.com", "b.com", "c.com"} {
		certSite(t, se, d)
	}
	se.acme.Validity = 10 * 24 * time.Hour
	se.req(t, "POST", "/api/v1/certificates", map[string]any{"domain": "a.com", "email": "x@a.com"})
	se.acme.Validity = 0
	se.req(t, "POST", "/api/v1/certificates", map[string]any{"domain": "b.com", "email": "x@a.com"})
	chain, key := certtest.Pair("c.com")
	se.req(t, "POST", "/api/v1/certificates/upload", map[string]any{"domain": "c.com", "cert": chain, "key": key})

	list := func(q string) []string {
		code, out := se.req(t, "GET", "/api/v1/certificates"+q, nil)
		if code != 200 {
			t.Fatalf("%s: %d %v", q, code, out)
		}
		var ds []string
		for _, r := range rowsOf(out) {
			ds = append(ds, r["domain"].(string))
		}
		return ds
	}
	for q, want := range map[string][]string{
		"":                         {"a.com", "b.com", "c.com"}, // soonest expiry first
		"?sort=-domain":            {"c.com", "b.com", "a.com"},
		"?filter[source]=custom":   {"c.com"},
		"?filter[status]=expiring": {"a.com"},
		"?filter[domain]=C.COM,a.com&sort=domain":           {"a.com", "c.com"},
		"?filter[domain]=b.com,c.com&filter[source]=custom": {"c.com"},
		"?filter[domain]=x-a.com":                           nil,
		"?q=B.CO":                                           {"b.com"},
		"?per_page=1&page=2&sort=domain":                    {"b.com"},
		"?page=9":                                           nil,
	} {
		if got := list(q); !reflect.DeepEqual(got, want) {
			t.Errorf("%q: got %v want %v", q, got, want)
		}
	}
	for _, q := range []string{"?sort=serial", "?per_page=0", "?filter[domain]=a.com,!"} {
		if code, _ := se.req(t, "GET", "/api/v1/certificates"+q, nil); code != 422 {
			t.Errorf("%s: %d", q, code)
		}
	}
}

func TestCertListExactDomainsBeforePagination(t *testing.T) {
	se := newSiteEnv(t)
	var inventory []rpc.CertInfo
	for i := range 125 {
		inventory = append(inventory, rpc.CertInfo{Domain: fmt.Sprintf("a%03d.example.com", i)})
	}
	inventory = append(inventory, rpc.CertInfo{Domain: "z.example.com"})
	se.h.on = func(action string, _ any) (any, bool) {
		return rpc.CertListResult{Certs: inventory}, action == rpc.ActionCertList
	}

	code, out := se.req(t, "GET", "/api/v1/certificates?sort=domain&per_page=1&filter[domain]=z.example.com", nil)
	if code != 200 {
		t.Fatalf("list: %d %v", code, out)
	}
	rows := rowsOf(out)
	if len(rows) != 1 || rows[0]["domain"] != "z.example.com" {
		t.Fatalf("filtered results: %v", rows)
	}
	if total := out["meta"].(map[string]any)["total"]; total != float64(1) {
		t.Fatalf("filtered total: %v", total)
	}
}

// listHelper is a Helper fake for the scheduler.
type listHelper struct {
	mu      sync.Mutex
	certs   []rpc.CertInfo
	renewed []string
	failFor string
}

func (l *listHelper) Call(_ context.Context, action string, args, out any) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	switch action {
	case rpc.ActionCertList:
		*(out.(*rpc.CertListResult)) = rpc.CertListResult{Certs: l.certs}
	case rpc.ActionCertRenew:
		d := args.(rpc.DomainArgs).Domain
		l.renewed = append(l.renewed, d)
		if d == l.failFor {
			return errors.New("fail")
		}
	}
	return nil
}

func TestRenewDue(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	day := 24 * time.Hour
	l := &listHelper{failFor: "bad.com", certs: []rpc.CertInfo{
		{Domain: "soon.com", Source: "acme", NotAfter: now.Add(20 * day)},
		{Domain: "bad.com", Source: "acme", NotAfter: now.Add(5 * day)},
		{Domain: "expired.com", Source: "acme", NotAfter: now.Add(-day)},
		{Domain: "later.com", Source: "acme", NotAfter: now.Add(60 * day)},
		{Domain: "custom.com", Source: "custom", NotAfter: now.Add(2 * day)},
	}}
	ce := &certs{h: rpc.NewClientWithCaller(l), now: func() time.Time { return now }}
	r, f, err := ce.renewDue(context.Background(), RenewWindow)
	if err != nil || !reflect.DeepEqual(r, []string{"soon.com", "expired.com"}) || !reflect.DeepEqual(f, []string{"bad.com"}) {
		t.Fatalf("%v %v %v", r, f, err)
	}
}

func TestRunRenewerTicksAndStops(t *testing.T) {
	now := time.Now()
	l := &listHelper{certs: []rpc.CertInfo{{Domain: "soon.com", Source: "acme", NotAfter: now.Add(time.Hour)}}}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		RunRenewer(ctx, rpc.NewClientWithCaller(l), 10*time.Millisecond, RenewWindow, func() time.Time { return now })
		close(done)
	}()
	deadline := time.After(2 * time.Second)
	for {
		l.mu.Lock()
		n := len(l.renewed)
		l.mu.Unlock()
		if n >= 2 {
			break
		}
		select {
		case <-deadline:
			t.Fatalf("renewer did not tick: %d", n)
		case <-time.After(5 * time.Millisecond):
		}
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("renewer did not stop")
	}
}
