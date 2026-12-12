package wwwalias

import (
	"context"
	"errors"
	"testing"

	"meow/internal/core/resolver"
)

// answers are the three DNS outcomes, produced by the real resolver.
func answers() map[string]resolver.Status {
	ctx := context.Background()
	static := resolver.Static("www.example.com")
	failing := resolver.Resolver{LookupHost: func(context.Context, string) ([]string, error) {
		return nil, errors.New("no resolver")
	}}
	return map[string]resolver.Status{
		"resolves": static.Lookup(ctx, "www.example.com").Status,
		"missing":  static.Lookup(ctx, "other.example.com").Status,
		"unknown":  failing.Lookup(ctx, "www.example.com").Status,
	}
}

func TestDecide(t *testing.T) {
	dns := answers()
	yes, no := true, false
	for _, tc := range []struct {
		name string
		req  Request
		want Decision
	}{
		{"new site resolves", Request{Phase: NewSite, DNS: dns["resolves"]}, Decision{Serve: true}},
		{"new site no record", Request{Phase: NewSite, DNS: dns["missing"]}, Decision{Notice: LeftOut}},
		{"new site lookup fails", Request{Phase: NewSite, DNS: dns["unknown"]}, Decision{}},
		{"new site chosen on without a record", Request{Phase: NewSite, Explicit: &yes, DNS: dns["missing"]}, Decision{Serve: true}},
		{"new site chosen off though it resolves", Request{Phase: NewSite, Explicit: &no, DNS: dns["resolves"]}, Decision{}},

		{"re-enable resolves", Request{Phase: ReEnable, DNS: dns["resolves"]}, Decision{Serve: true}},
		{"re-enable lookup fails keeps www", Request{Phase: ReEnable, DNS: dns["unknown"]}, Decision{Serve: true}},
		{"re-enable no record leaves it out", Request{Phase: ReEnable, DNS: dns["missing"]}, Decision{Notice: LeftOut}},
		{"re-enable chosen off", Request{Phase: ReEnable, Explicit: &no, DNS: dns["unknown"]}, Decision{}},
		{"re-enable https cert lacks www", Request{Phase: ReEnable, DNS: dns["resolves"], HTTPS: true}, Decision{}},
		{"re-enable https cert covers www", Request{Phase: ReEnable, DNS: dns["resolves"], HTTPS: true, CertCovers: true}, Decision{Serve: true}},

		{"edit keeps www", Request{Phase: Edit, VhostServes: true}, Decision{Serve: true}},
		{"edit keeps no www", Request{Phase: Edit}, Decision{}},
		{"edit turns www off", Request{Phase: Edit, Explicit: &no, VhostServes: true, HTTPS: true}, Decision{}},
		{"edit turns www on over https the cert lacks", Request{Phase: Edit, Explicit: &yes, HTTPS: true}, Decision{Serve: true, Refuse: true}},
		{"edit turns www on over https the cert covers", Request{Phase: Edit, Explicit: &yes, HTTPS: true, CertCovers: true}, Decision{Serve: true}},
		{"edit keeps www the cert lacks", Request{Phase: Edit, VhostServes: true, HTTPS: true}, Decision{Serve: true}},

		{"certificate resolves", Request{Phase: Certificate, VhostServes: true, DNS: dns["resolves"]}, Decision{Serve: true}},
		{"certificate lookup fails keeps www", Request{Phase: Certificate, VhostServes: true, DNS: dns["unknown"]}, Decision{Serve: true}},
		{"certificate no record drops www", Request{Phase: Certificate, VhostServes: true, DNS: dns["missing"]}, Decision{Drop: true, Notice: LeftOut}},
		{"certificate vhost without www", Request{Phase: Certificate, DNS: dns["missing"]}, Decision{}},
		{"certificate www chosen on", Request{Phase: Certificate, Explicit: &yes, DNS: dns["missing"]}, Decision{Serve: true}},
		{"certificate www chosen off", Request{Phase: Certificate, Explicit: &no, VhostServes: true, DNS: dns["resolves"]}, Decision{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := Decide(tc.req); got != tc.want {
				t.Fatalf("Decide = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestNeedsDNS(t *testing.T) {
	yes := true
	for _, tc := range []struct {
		req  Request
		want bool
	}{
		{Request{Phase: NewSite}, true},
		{Request{Phase: ReEnable}, true},
		{Request{Phase: NewSite, Explicit: &yes}, false},
		{Request{Phase: Edit}, false},
		{Request{Phase: Certificate, VhostServes: true}, true},
		{Request{Phase: Certificate}, false},
	} {
		if got := tc.req.NeedsDNS(); got != tc.want {
			t.Errorf("%+v: NeedsDNS = %v, want %v", tc.req, got, tc.want)
		}
	}
}

func TestReachabilityNotices(t *testing.T) {
	dns := answers()
	if n := Reachability(dns["resolves"]); n != NoNotice || n.Text("example.com") != "" {
		t.Fatalf("resolving alias: %v", n)
	}
	if n := Reachability(dns["missing"]); n != NoRecord || n.Text("example.com") == "" {
		t.Fatalf("missing alias: %v", n)
	}
	if n := Reachability(dns["unknown"]); n != Unchecked || n.Text("example.com") == "" {
		t.Fatalf("unchecked alias: %v", n)
	}
}

func TestCoversSite(t *testing.T) {
	for _, tc := range []struct {
		domain, serves, alias, want bool
	}{
		{true, false, false, true},
		{true, true, false, false},
		{true, true, true, true},
		{false, false, false, false},
	} {
		if got := CoversSite(tc.domain, tc.serves, tc.alias); got != tc.want {
			t.Errorf("%+v: %v", tc, got)
		}
	}
}
