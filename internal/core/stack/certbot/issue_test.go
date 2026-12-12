package certbot

import (
	"slices"
	"strings"
	"testing"
)

func TestMethodsBuildOnePlanTwoWays(t *testing.T) {
	for _, tc := range []struct {
		name   string
		method Method
		plan   Plan
		want   string
	}{
		{"nginx plugin, domain only", NginxPlugin{}, Plan{Domain: "example.com", Email: "a@example.com"},
			"--nginx -d example.com --redirect --non-interactive --agree-tos -m a@example.com"},
		{"nginx plugin, www, staging", NginxPlugin{Staging: true}, Plan{Domain: "example.com", WWW: true, Email: "a@example.com"},
			"--nginx -d example.com -d www.example.com --redirect --non-interactive --agree-tos -m a@example.com --staging"},
		{"webroot, domain only", Webroot{Dir: "/acme", ConfigDir: "/le"}, Plan{Domain: "example.com", Email: "a@example.com"},
			"certonly --webroot -w /acme --cert-name example.com -d example.com --non-interactive --agree-tos --keep-until-expiring --config-dir /le -m a@example.com"},
		{"webroot, www widening a certificate", Webroot{Dir: "/acme", ConfigDir: "/le"}, Plan{Domain: "example.com", WWW: true, Expand: true},
			"certonly --webroot -w /acme --cert-name example.com -d example.com -d www.example.com --expand --non-interactive --agree-tos --keep-until-expiring --config-dir /le --register-unsafely-without-email"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := strings.Join(tc.method.Args(tc.plan), " "); got != tc.want {
				t.Fatalf("args\n got %s\nwant %s", got, tc.want)
			}
		})
	}
	if names := (Plan{Domain: "example.com", WWW: true}).Names(); !slices.Equal(names, []string{"example.com", "www.example.com"}) {
		t.Fatalf("names %v", names)
	}
}

func TestDefaultEmail(t *testing.T) {
	for _, tc := range []struct {
		explicit  string
		fallbacks []string
		want      string
	}{
		{"a@example.com", []string{"b@example.com"}, "a@example.com"},
		{"", []string{"", "b@example.com", "c@example.com"}, "b@example.com"},
		{"", nil, ""},
	} {
		if got := DefaultEmail(tc.explicit, tc.fallbacks...); got != tc.want {
			t.Errorf("DefaultEmail(%q, %v) = %q, want %q", tc.explicit, tc.fallbacks, got, tc.want)
		}
	}
}
