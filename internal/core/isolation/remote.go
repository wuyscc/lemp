package isolation

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"meow/internal/core/sys"
)

const defaultMeowBin = "/usr/local/bin/meow"

// Accounts creates and removes the system account and folder tree of one site.
type Accounts interface {
	Provision(ctx context.Context, domain, wantUser string) (Entry, Paths, error)
	Remove(ctx context.Context, domain string) error
}

// Remote satisfies Accounts by running "meow isolation account ..." outside the caller's sandbox.
type Remote struct {
	Runner sys.Runner
	Root   string
	Meow   string // "/usr/local/bin/meow"
}

func (r Remote) meowBin() string {
	if r.Meow != "" {
		return r.Meow
	}
	return defaultMeowBin
}

func (r Remote) runner() sys.Runner {
	if r.Runner != nil {
		return r.Runner
	}
	return sys.Exec{}
}

// Provision creates the site account and folder tree outside the caller's sandbox.
func (r Remote) Provision(ctx context.Context, domain, wantUser string) (Entry, Paths, error) {
	paths, err := PathsFor(r.Root, domain)
	if err != nil {
		return Entry{}, Paths{}, err
	}
	if wantUser != "" && !ValidUser(wantUser) {
		return Entry{}, Paths{}, fmt.Errorf("invalid user name %q", wantUser)
	}
	args := []string{"--wait", "--pipe", "--collect", "--quiet", r.meowBin(), "isolation", "account", "add", domain}
	if wantUser != "" {
		args = append(args, "--user", wantUser)
	}
	res, err := r.runner().Run(ctx, sys.Cmd{Name: "systemd-run", Args: args})
	if err != nil {
		return Entry{}, Paths{}, remoteErr(res, err)
	}
	var e Entry
	if err := json.Unmarshal(bytes.TrimSpace(res.Stdout), &e); err != nil {
		return Entry{}, Paths{}, fmt.Errorf("decode account entry: %w", err)
	}
	return e, paths, nil
}

// Remove deletes the site account outside the caller's sandbox.
func (r Remote) Remove(ctx context.Context, domain string) error {
	if _, err := PathsFor(r.Root, domain); err != nil {
		return err
	}
	args := []string{"--wait", "--pipe", "--collect", "--quiet", r.meowBin(), "isolation", "account", "remove", domain}
	res, err := r.runner().Run(ctx, sys.Cmd{Name: "systemd-run", Args: args})
	if err != nil {
		return remoteErr(res, err)
	}
	return nil
}

func remoteErr(res sys.Result, err error) error {
	if msg := strings.TrimSpace(string(res.Stderr)); msg != "" {
		return fmt.Errorf("%s: %w", msg, err)
	}
	return err
}

// AddPMA creates the dedicated meow-pma system user outside the caller's sandbox.
func (r Remote) AddPMA(ctx context.Context) error {
	args := []string{"--wait", "--pipe", "--collect", "--quiet", r.meowBin(), "isolation", "account", "pma", "add"}
	res, err := r.runner().Run(ctx, sys.Cmd{Name: "systemd-run", Args: args})
	if err != nil {
		return remoteErr(res, err)
	}
	return nil
}

// RemovePMA removes the dedicated meow-pma system user outside the caller's sandbox.
func (r Remote) RemovePMA(ctx context.Context) error {
	args := []string{"--wait", "--pipe", "--collect", "--quiet", r.meowBin(), "isolation", "account", "pma", "remove"}
	res, err := r.runner().Run(ctx, sys.Cmd{Name: "systemd-run", Args: args})
	if err != nil {
		return remoteErr(res, err)
	}
	return nil
}
