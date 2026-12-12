// Package resolver answers whether a host name resolves in DNS. The CLI and
// the panel helper both ask it before naming a host in a vhost or a
// certificate request.
package resolver

import (
	"context"
	"errors"
	"net"
	"time"
)

// Timeout bounds one lookup.
const Timeout = 5 * time.Second

// Status is what a lookup found.
type Status int

const (
	// Unknown: the lookup failed for another reason (timeout, no resolver),
	// so it says nothing about the record.
	Unknown Status = iota
	// Found: the name has at least one address.
	Found
	// NotFound: the name does not exist (NXDOMAIN) or has no addresses.
	NotFound
)

// Answer is the result of one lookup.
type Answer struct {
	Status Status
	Addrs  []string // the addresses when Status is Found
}

// Resolver looks up host names. The zero value uses the system resolver.
type Resolver struct {
	// LookupHost replaces net.DefaultResolver.LookupHost (tests inject fakes).
	LookupHost func(ctx context.Context, host string) ([]string, error)
}

// Lookup asks DNS for host's addresses within Timeout.
func (r Resolver) Lookup(ctx context.Context, host string) Answer {
	ctx, cancel := context.WithTimeout(ctx, Timeout)
	defer cancel()
	lookup := r.LookupHost
	if lookup == nil {
		lookup = net.DefaultResolver.LookupHost
	}
	addrs, err := lookup(ctx, host)
	if err != nil {
		var dnsErr *net.DNSError
		if errors.As(err, &dnsErr) && dnsErr.IsNotFound {
			return Answer{Status: NotFound}
		}
		return Answer{Status: Unknown}
	}
	if len(addrs) == 0 {
		return Answer{Status: NotFound}
	}
	return Answer{Status: Found, Addrs: addrs}
}

// Resolves reports whether host has an address. A failed lookup counts as no.
func (r Resolver) Resolves(ctx context.Context, host string) bool {
	return r.Lookup(ctx, host).Status == Found
}

// Static returns a resolver that knows only hosts: each listed host resolves
// to 192.0.2.1 and every other name does not exist.
func Static(hosts ...string) Resolver {
	known := make(map[string]bool, len(hosts))
	for _, h := range hosts {
		known[h] = true
	}
	return Resolver{LookupHost: func(_ context.Context, host string) ([]string, error) {
		if known[host] {
			return []string{"192.0.2.1"}, nil
		}
		return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
	}}
}

// AllResolve returns a resolver for which every name resolves to 192.0.2.1.
func AllResolve() Resolver {
	return Resolver{LookupHost: func(context.Context, string) ([]string, error) {
		return []string{"192.0.2.1"}, nil
	}}
}
