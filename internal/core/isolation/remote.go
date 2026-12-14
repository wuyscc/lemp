package isolation

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"meow/internal/core/hostunit"
	"meow/internal/core/sys"
)

const defaultMeowBin = "/usr/local/bin/meow"

// Accounts creates and removes the system account and folder tree of one site.
type Accounts interface {
	ProvisionForCreation(ctx context.Context, domain, wantUser, key string) (Entry, Paths, error)
	Retire(ctx context.Context, domain, id string, deleteFiles bool) error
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

func (r Remote) hostRunner() hostunit.Runner {
	return hostunit.Runner{Sys: r.Runner}
}

// Provision creates the site account and folder tree outside the caller's sandbox.
func (r Remote) Provision(ctx context.Context, domain, wantUser string) (Entry, Paths, error) {
	return r.ProvisionForCreation(ctx, domain, wantUser, "")
}

func (r Remote) ProvisionForCreation(ctx context.Context, domain, wantUser, key string) (Entry, Paths, error) {
	paths, err := PathsFor(r.Root, domain)
	if err != nil {
		return Entry{}, Paths{}, err
	}
	if wantUser != "" && !ValidUser(wantUser) {
		return Entry{}, Paths{}, fmt.Errorf("invalid user name %q", wantUser)
	}
	cmd := []string{r.meowBin(), "isolation", "account", "add", domain}
	if wantUser != "" {
		cmd = append(cmd, "--user", wantUser)
	}
	if key != "" {
		if !ValidCreationKey(key) {
			return Entry{}, Paths{}, errors.New("invalid site creation key")
		}
		cmd = append(cmd, "--creation-key", key)
	}
	res, err := r.hostRunner().RunSync(ctx, hostunit.UnitSpec{Command: cmd})
	if err != nil {
		return Entry{}, Paths{}, remoteErr(res, err)
	}
	var e Entry
	if err := json.Unmarshal(bytes.TrimSpace(res.Stdout), &e); err != nil {
		return Entry{}, Paths{}, fmt.Errorf("decode account entry: %w", err)
	}
	if key != "" && (e.Domain != domain || e.CreationKey != key) {
		return Entry{}, Paths{}, errors.New("account entry does not match the site creation")
	}
	return e, paths, nil
}

// Remove deletes the site account outside the caller's sandbox.
func (r Remote) Remove(ctx context.Context, domain string) error {
	return r.Retire(ctx, domain, "", false)
}

func (r Remote) Retire(ctx context.Context, domain, id string, deleteFiles bool) error {
	if _, err := PathsFor(r.Root, domain); err != nil {
		return err
	}
	if (id != "" || deleteFiles) && !ValidID(id) {
		return errors.New("invalid site identity")
	}
	cmd := []string{r.meowBin(), "isolation", "account", "remove", domain}
	if id != "" {
		cmd = append(cmd, "--host-id", id)
	}
	if deleteFiles {
		cmd = append(cmd, "--delete-files")
	}
	res, err := r.hostRunner().RunSync(ctx, hostunit.UnitSpec{Command: cmd})
	if err != nil {
		return remoteErr(res, err)
	}
	return nil
}

func remoteErr(res sys.Result, err error) error {
	wrapped := err
	if msg := strings.TrimSpace(string(res.Stderr)); msg != "" {
		wrapped = fmt.Errorf("%s: %w", msg, err)
	}
	var ee *sys.ExitError
	if errors.As(err, &ee) {
		switch ee.Code {
		case ExitSiteFilesExist:
			return wrapSentinel(ErrSiteFilesExist, wrapped)
		case ExitUserTaken:
			return wrapSentinel(ErrUserTaken, wrapped)
		case ExitUserMismatch:
			return wrapSentinel(ErrUserMismatch, wrapped)
		}
	}
	return wrapped
}

// AddPMA creates the dedicated meow-pma system user outside the caller's sandbox.
func (r Remote) AddPMA(ctx context.Context) error {
	res, err := r.hostRunner().RunSync(ctx, hostunit.UnitSpec{
		Command: []string{r.meowBin(), "isolation", "account", "pma", "add"},
	})
	if err != nil {
		return remoteErr(res, err)
	}
	return nil
}

// RemovePMA removes the dedicated meow-pma system user outside the caller's sandbox.
func (r Remote) RemovePMA(ctx context.Context) error {
	res, err := r.hostRunner().RunSync(ctx, hostunit.UnitSpec{
		Command: []string{r.meowBin(), "isolation", "account", "pma", "remove"},
	})
	if err != nil {
		return remoteErr(res, err)
	}
	return nil
}
