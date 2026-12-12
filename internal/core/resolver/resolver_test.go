package resolver

import (
	"context"
	"errors"
	"net"
	"testing"
)

func TestLookup(t *testing.T) {
	for _, tc := range []struct {
		name  string
		addrs []string
		err   error
		want  Status
	}{
		{"found", []string{"192.0.2.1"}, nil, Found},
		{"nxdomain", nil, &net.DNSError{Err: "no such host", IsNotFound: true}, NotFound},
		{"no addresses", nil, nil, NotFound},
		{"timeout", nil, &net.DNSError{Err: "i/o timeout", IsTimeout: true}, Unknown},
		{"other error", nil, errors.New("boom"), Unknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := Resolver{LookupHost: func(context.Context, string) ([]string, error) { return tc.addrs, tc.err }}
			got := r.Lookup(context.Background(), "www.example.com")
			if got.Status != tc.want {
				t.Fatalf("status %v, want %v", got.Status, tc.want)
			}
			if r.Resolves(context.Background(), "www.example.com") != (tc.want == Found) {
				t.Fatal("Resolves disagrees with Lookup")
			}
		})
	}
}

func TestStatic(t *testing.T) {
	r := Static("example.com")
	if a := r.Lookup(context.Background(), "example.com"); a.Status != Found || len(a.Addrs) != 1 {
		t.Fatalf("known host: %+v", a)
	}
	if a := r.Lookup(context.Background(), "www.example.com"); a.Status != NotFound {
		t.Fatalf("unknown host: %+v", a)
	}
}
