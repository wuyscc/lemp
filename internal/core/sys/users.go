package sys

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/user"
	"strconv"
	"strings"
)

// RunnerFunc adapts a function to the Runner interface.
type RunnerFunc func(ctx context.Context, c Cmd) (Result, error)

// Run implements Runner.
func (f RunnerFunc) Run(ctx context.Context, c Cmd) (Result, error) {
	return f(ctx, c)
}

// EnsureSystemUser creates a nologin system user and matching primary group if
// the user does not already exist. When home is non-empty it is passed as
// --home-dir (with --no-create-home).
func EnsureSystemUser(ctx context.Context, r Runner, name, home string) error {
	if r == nil {
		return errors.New("runner is not configured")
	}
	if name == "" {
		return errors.New("system user name is empty")
	}
	if _, err := r.Run(ctx, Cmd{Name: "id", Args: []string{name}}); err == nil {
		return nil
	}
	return CreateSystemUser(ctx, r, name, home)
}

// CreateSystemUser is EnsureSystemUser for a user that must be new: useradd
// fails if the name exists, so another account is never adopted.
func CreateSystemUser(ctx context.Context, r Runner, name, home string) error {
	if r == nil {
		return errors.New("runner is not configured")
	}
	if name == "" {
		return errors.New("system user name is empty")
	}
	args := []string{"--system", "--user-group"}
	if home != "" {
		args = append(args, "--home-dir", home)
	}
	args = append(args, "--no-create-home", "--shell", "/usr/sbin/nologin", name)
	res, err := r.Run(ctx, Cmd{Name: "useradd", Args: args, Stdout: io.Discard})
	if err != nil {
		const limit = 4096
		stderr := res.Stderr[max(0, len(res.Stderr)-limit):]
		if msg := strings.TrimSpace(string(stderr)); msg != "" {
			return fmt.Errorf("%w: %s", err, msg)
		}
	}
	return err
}

// RemoveSystemUser deletes the named system user if it exists.
func RemoveSystemUser(ctx context.Context, r Runner, name string) error {
	if r == nil {
		return errors.New("runner is not configured")
	}
	if name == "" {
		return errors.New("system user name is empty")
	}
	if _, err := r.Run(ctx, Cmd{Name: "id", Args: []string{name}}); err != nil {
		// Only an exit status means "no such user".
		var exit *ExitError
		if errors.As(err, &exit) {
			return nil
		}
		return err
	}
	_, err := r.Run(ctx, Cmd{Name: "userdel", Args: []string{name}})
	return err
}

func chownSpec(owner, group string) (string, error) {
	switch {
	case owner != "" && group != "":
		return owner + ":" + group, nil
	case owner != "":
		return owner, nil
	case group != "":
		return ":" + group, nil
	default:
		return "", errors.New("owner and group are both empty")
	}
}

// Chown changes ownership of path (non-recursive). Either owner or group may be
// empty, but not both.
func Chown(ctx context.Context, r Runner, path, owner, group string) error {
	if r == nil {
		return errors.New("runner is not configured")
	}
	spec, err := chownSpec(owner, group)
	if err != nil {
		return err
	}
	_, err = r.Run(ctx, Cmd{Name: "chown", Args: []string{spec, path}})
	return err
}

// ChownR recursively changes ownership of path. Either owner or group may be
// empty, but not both.
func ChownR(ctx context.Context, r Runner, path, owner, group string) error {
	if r == nil {
		return errors.New("runner is not configured")
	}
	spec, err := chownSpec(owner, group)
	if err != nil {
		return err
	}
	_, err = r.Run(ctx, Cmd{Name: "chown", Args: []string{"-R", spec, path}})
	return err
}

// ChownGroup sets the group ownership of path. When r is non-nil it runs
// `chown :<group> <path>`; when r is nil it resolves group via os/user and
// calls os.Chown directly.
func ChownGroup(ctx context.Context, r Runner, path, group string) error {
	if group == "" {
		return errors.New("group is empty")
	}
	if r != nil {
		return Chown(ctx, r, path, "", group)
	}
	var gidStr string
	if u, err := user.Lookup(group); err == nil {
		gidStr = u.Gid
	} else if g, gerr := user.LookupGroup(group); gerr == nil {
		gidStr = g.Gid
	} else {
		return err
	}
	gid, err := strconv.Atoi(gidStr)
	if err != nil {
		return err
	}
	return os.Chown(path, -1, gid)
}

// SetWebTreePerms applies recursive ownership and directory/file modes to dir.
// Empty owner+group, dirMode, or fileMode skips that step.
func SetWebTreePerms(ctx context.Context, r Runner, dir, owner, group, dirMode, fileMode string) error {
	if r == nil {
		return errors.New("runner is not configured")
	}
	if owner != "" || group != "" {
		if err := ChownR(ctx, r, dir, owner, group); err != nil {
			return err
		}
	}
	if dirMode != "" {
		if _, err := r.Run(ctx, Cmd{
			Name: "find",
			Args: []string{dir, "-type", "d", "-exec", "chmod", dirMode, "{}", "+"},
		}); err != nil {
			return err
		}
	}
	if fileMode != "" {
		if _, err := r.Run(ctx, Cmd{
			Name: "find",
			Args: []string{dir, "-type", "f", "-exec", "chmod", fileMode, "{}", "+"},
		}); err != nil {
			return err
		}
	}
	return nil
}
