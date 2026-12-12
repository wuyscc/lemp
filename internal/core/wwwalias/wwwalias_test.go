package wwwalias

import (
	"context"
	"errors"
	"net"
	"testing"

	"meow/internal/core/resolver"
)

const domain = "example.com"

// dns is a resolver whose lookup of the alias gives answer ("resolves",
// "missing" or "unknown"), counting the lookups in *calls.
func dns(answer string, calls *int) resolver.Resolver {
	return resolver.Resolver{LookupHost: func(_ context.Context, host string) ([]string, error) {
		*calls++
		if host != Name(domain) {
			return nil, errors.New("unexpected lookup of " + host)
		}
		switch answer {
		case "resolves":
			return []string{"192.0.2.1"}, nil
		case "missing":
			return nil, &net.DNSError{Err: "no such host", IsNotFound: true}
		}
		return nil, errors.New("no resolver")
	}}
}

func TestDecide(t *testing.T) {
	yes, no := true, false
	withWWW := []string{domain, Name(domain)}
	bare := []string{domain}
	served := Outcome{Serve: true, ServerName: domain + " " + Name(domain)}
	plain := Outcome{ServerName: domain}
	skipped := Outcome{ServerName: domain, Skipped: true}
	for _, tc := range []struct {
		name string
		f    Facts
		dns  string // "" = the rule must not look the alias up
		want Outcome
	}{
		{"new site resolves", Facts{Phase: NewSite}, "resolves", served},
		{"new site no record", Facts{Phase: NewSite}, "missing", skipped},
		{"new site lookup fails", Facts{Phase: NewSite}, "unknown", plain},
		{"new site chosen on without a record", Facts{Phase: NewSite, Explicit: &yes}, "", served},
		{"new site chosen off", Facts{Phase: NewSite, Explicit: &no}, "", plain},
		{"new site https cert lacks www", Facts{Phase: NewSite, Cert: true, CertNames: bare}, "resolves", plain},

		{"re-enable resolves", Facts{Phase: ReEnable}, "resolves", served},
		{"re-enable lookup fails keeps www", Facts{Phase: ReEnable}, "unknown", served},
		{"re-enable no record leaves it out", Facts{Phase: ReEnable}, "missing", skipped},
		{"re-enable chosen off", Facts{Phase: ReEnable, Explicit: &no}, "", plain},
		{"re-enable https cert lacks www", Facts{Phase: ReEnable, Cert: true, CertNames: bare}, "resolves", plain},
		{"re-enable https cert covers www", Facts{Phase: ReEnable, Cert: true, CertNames: withWWW}, "resolves", served},
		{"re-enable https wildcard covers www", Facts{Phase: ReEnable, Cert: true, CertNames: []string{domain, "*.example.com"}}, "unknown", served},

		{"edit keeps www", Facts{Phase: Edit, VhostNames: withWWW}, "", served},
		{"edit keeps no www", Facts{Phase: Edit, VhostNames: bare}, "", plain},
		{"edit turns www off", Facts{Phase: Edit, Explicit: &no, VhostNames: withWWW, Cert: true, CertNames: withWWW}, "", plain},
		{"edit turns www on over https the cert lacks", Facts{Phase: Edit, Explicit: &yes, VhostNames: bare, Cert: true, CertNames: bare}, "",
			Outcome{Serve: true, ServerName: served.ServerName, Refuse: true}},
		{"edit turns www on over https the cert covers", Facts{Phase: Edit, Explicit: &yes, VhostNames: bare, Cert: true, CertNames: withWWW}, "", served},
		{"edit keeps www the cert lacks", Facts{Phase: Edit, VhostNames: withWWW, Cert: true, CertNames: bare}, "", served},

		{"certificate resolves", Facts{Phase: Certificate, VhostNames: withWWW}, "resolves", served},
		{"certificate lookup fails keeps www", Facts{Phase: Certificate, VhostNames: withWWW}, "unknown", served},
		{"certificate no record drops www", Facts{Phase: Certificate, VhostNames: withWWW}, "missing",
			Outcome{ServerName: domain, Drop: true, Skipped: true}},
		{"certificate vhost without www", Facts{Phase: Certificate, VhostNames: bare}, "", plain},
		{"certificate no vhost", Facts{Phase: Certificate}, "", plain},
		{"certificate www chosen on", Facts{Phase: Certificate, Explicit: &yes}, "", served},
		{"certificate www chosen off", Facts{Phase: Certificate, Explicit: &no, VhostNames: withWWW}, "", plain},
		{"certificate widens one that lacks www", Facts{Phase: Certificate, VhostNames: withWWW, Cert: true, CertNames: bare}, "resolves",
			Outcome{Serve: true, ServerName: served.ServerName, Expand: true}},
		{"certificate renews one that covers www", Facts{Phase: Certificate, VhostNames: withWWW, Cert: true, CertNames: withWWW}, "resolves", served},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := tc.f
			f.Domain = domain
			calls := 0
			f.DNS = dns(tc.dns, &calls)
			if got := Decide(context.Background(), f); got != tc.want {
				t.Fatalf("Decide = %+v, want %+v", got, tc.want)
			}
			if wantCalls := map[bool]int{true: 0, false: 1}[tc.dns == ""]; calls != wantCalls {
				t.Fatalf("looked the alias up %d times, want %d", calls, wantCalls)
			}
		})
	}
}

func TestReport(t *testing.T) {
	yes := true
	for _, tc := range []struct {
		name     string
		serves   bool
		explicit *bool
		dns      resolver.Status
		notice   string
		skipped  bool
	}{
		{"served and resolves", true, nil, resolver.Found, "", false},
		{"served without a record", true, &yes, resolver.NotFound, "www.example.com is on, but it has no DNS record yet. Add the record so visitors can reach it.", false},
		{"served unchecked", true, nil, resolver.Unknown, "www.example.com is on, but its DNS record could not be checked. Make sure the record exists.", false},
		{"detection left it out", false, nil, resolver.NotFound, "", true},
		{"left out by a failed lookup is not skipped", false, nil, resolver.Unknown, "", false},
		{"chosen off is not skipped", false, new(bool), resolver.NotFound, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			notice, skipped := Report(domain, tc.serves, tc.explicit, tc.dns)
			if notice != tc.notice || skipped != tc.skipped {
				t.Fatalf("Report = %q, %v; want %q, %v", notice, skipped, tc.notice, tc.skipped)
			}
		})
	}
}

func TestCoversSite(t *testing.T) {
	withWWW := []string{domain, Name(domain)}
	for _, tc := range []struct {
		name       string
		vhost      []string
		cert       []string
		wantCovers bool
	}{
		{"domain only", []string{domain}, []string{domain}, true},
		{"vhost names www the cert lacks", withWWW, []string{domain}, false},
		{"cert covers both", withWWW, withWWW, true},
		{"wildcard covers www", withWWW, []string{"EXAMPLE.com", "*.example.com"}, true},
		{"cert lacks the domain", []string{domain}, []string{"other.com"}, false},
	} {
		if got := CoversSite(domain, tc.vhost, tc.cert); got != tc.wantCovers {
			t.Errorf("%s: CoversSite = %v", tc.name, got)
		}
	}
}
