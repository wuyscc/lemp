package isolation

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/user"
	"strconv"

	"meow/internal/core/sys"
)

// Labeler sets the SELinux type of a directory tree; "" is writable web
// content.
type Labeler interface {
	SELinuxPath(ctx context.Context, dir, typ string) error
}

// Provisioner creates and removes the account and folder tree of one site.
type Provisioner struct {
	Runner sys.Runner
	Root   string
	Labels Labeler                                     // may be nil
	Lookup func(name string) (uid, gid int, err error) // nil = os/user
	// Pools lists the PHP pool files of a site that exist. While one does, its
	// account must stay: PHP-FPM will not start a pool of a missing user, and
	// stops every pool of that version with it. nil = the site has none.
	Pools func(domain string) ([]string, error)
}

// Provision creates the user and folders of domain and registers it as
// StateProvisioning; Activate marks it done. An empty wantUser picks a name.
// A failure leaves no account and no entry behind.
func (p Provisioner) Provision(ctx context.Context, domain, wantUser string) (Entry, Paths, error) {
	return p.ProvisionForCreation(ctx, domain, wantUser, "")
}

// ProvisionForCreation can recover the account prepared for the same panel request.
func (p Provisioner) ProvisionForCreation(ctx context.Context, domain, wantUser, key string) (Entry, Paths, error) {
	fail := func(err error) (Entry, Paths, error) { return Entry{}, Paths{}, err }
	paths, err := PathsFor(p.Root, domain)
	if err != nil {
		return fail(err)
	}
	if wantUser != "" && !ValidUser(wantUser) {
		return fail(fmt.Errorf("invalid user name %q", wantUser))
	}
	if key != "" && !ValidCreationKey(key) {
		return fail(errors.New("invalid site creation key"))
	}
	reg := RegistryAt(p.Root)
	old, registered, err := reg.Get(domain)
	if err != nil {
		return fail(err)
	}
	if key != "" && old.CreationKey == key && old.State == StateActive {
		if wantUser != "" && old.User != wantUser {
			return fail(fmt.Errorf("site account was already prepared with user %s", old.User))
		}
		owns, err := p.ownsAccount(old)
		if err != nil {
			return fail(err)
		}
		if !owns {
			return fail(fmt.Errorf("site account %s no longer matches the registry", old.User))
		}
		return old, paths, nil
	}
	if old.State == StateActive || registered && old.CreationKey != key {
		return fail(fmt.Errorf("%s is already an isolated site", domain))
	}
	if err := checkNoCode(paths.Code); err != nil {
		return fail(err)
	}
	if registered { // an earlier run was interrupted
		if err := p.Remove(ctx, domain); err != nil {
			return fail(err)
		}
	}
	name, err := p.pickUser(ctx, domain, wantUser)
	if err != nil {
		return fail(err)
	}
	id, err := NewID()
	if err != nil {
		return fail(err)
	}
	// Registered before useradd: this reserves the name against another run,
	// and a killed run leaves a trace to clean up.
	e := Entry{Domain: domain, ID: id, User: name, State: StateProvisioning, CreationKey: key}
	if err := reg.reserve(e); err != nil {
		return fail(err)
	}
	if err := sys.CreateSystemUser(ctx, p.Runner, name, paths.Base); err != nil {
		return fail(errors.Join(err, reg.Delete(domain)))
	}
	if err := p.setUp(ctx, &e, paths); err != nil {
		// Still undo when the failure is the user pressing Ctrl-C.
		return fail(errors.Join(err, p.undo(context.WithoutCancel(ctx), e, paths)))
	}
	return e, paths, nil
}

// Activate marks a provisioned site as complete.
func (p Provisioner) Activate(domain string) error {
	e, err := p.registered(domain)
	if err != nil {
		return err
	}
	e.State = StateActive
	return RegistryAt(p.Root).Put(e)
}

// Repair re-applies the owners and modes of the layout. It refuses if the
// account is not the one made for the site, which would get the files.
func (p Provisioner) Repair(ctx context.Context, domain string) error {
	e, err := p.registered(domain)
	if err != nil {
		return err
	}
	paths, err := PathsFor(p.Root, domain)
	if err != nil {
		return err
	}
	ours, err := p.ownsAccount(e)
	if err != nil {
		return err
	}
	if !ours {
		return fmt.Errorf("user %s is missing or no longer has UID %d", e.User, e.UID)
	}
	return p.applyLayout(ctx, paths, e.User)
}

// Remove deletes the account and the entry of domain but keeps its files. An
// unregistered domain is left alone. The account goes only once nothing of it
// is left to run: a later account may get its UID, and its name.
func (p Provisioner) Remove(ctx context.Context, domain string) error {
	reg := RegistryAt(p.Root)
	e, ok, err := reg.Get(domain)
	if err != nil || !ok {
		return err
	}
	paths, err := PathsFor(p.Root, domain)
	if err != nil {
		return err
	}
	ours, err := p.ownsAccount(e)
	if err != nil {
		return err
	}
	if !ours {
		// Someone else's account now, or none: nothing of it is ours to stop.
		if err := p.handBack(ctx, paths); err != nil {
			return err
		}
		return reg.Delete(domain)
	}
	if err := p.retire(ctx, e, paths); err != nil {
		return err
	}
	return reg.Delete(domain)
}

// retire deletes the account of e, which must be the site's own, and first
// everything that would outlive it. Each step can be run again.
func (p Provisioner) retire(ctx context.Context, e Entry, paths Paths) error {
	if p.Pools != nil {
		pools, err := p.Pools(e.Domain)
		if err != nil {
			return err
		}
		if len(pools) > 0 {
			return fmt.Errorf("%s still exists, so user %s is kept; delete it, then run the command again", pools[0], e.User)
		}
	}
	// Cron and at first: they could start a process after the kill.
	if err := p.dropSchedules(e); err != nil {
		return err
	}
	if err := p.killAll(ctx, e); err != nil {
		return fmt.Errorf("%w; user %s is kept, run the command again", err, e.User)
	}
	// With no process left, nothing can add a file of the UID meanwhile.
	if err := p.handBack(ctx, paths); err != nil {
		return err
	}
	if err := p.dropTempFiles(e); err != nil {
		return err
	}
	return sys.RemoveSystemUser(ctx, p.Runner, e.User)
}

func (p Provisioner) registered(domain string) (Entry, error) {
	e, ok, err := RegistryAt(p.Root).Get(domain)
	if err == nil && !ok {
		err = fmt.Errorf("%s is not an isolated site", domain)
	}
	return e, err
}

// setUp is everything after useradd. It records the account's ids in e.
func (p Provisioner) setUp(ctx context.Context, e *Entry, paths Paths) error {
	uid, gid, err := p.lookup(e.User)
	if err != nil {
		return err
	}
	if uid <= 0 {
		return fmt.Errorf("user %s has UID %d", e.User, uid)
	}
	e.UID, e.GID = uid, gid
	if err := RegistryAt(p.Root).Put(*e); err != nil {
		return err
	}
	if err := p.applyLayout(ctx, paths, e.User); err != nil {
		return err
	}
	// An earlier site of this domain may have left files here. The layout has
	// just checked that these are real directories.
	for _, dir := range []string{paths.Tmp, paths.Sessions} {
		if err := EmptyDir(dir); err != nil {
			return err
		}
	}
	// Old logs are kept, and PHP must be able to append to them.
	if err := sys.ChownR(ctx, p.Runner, paths.PHPLogs, e.User, e.User); err != nil {
		return err
	}
	if p.Labels == nil {
		return nil
	}
	for _, l := range []struct{ dir, typ string }{
		{paths.Code, ""},
		{paths.Tmp, ""},
		{paths.Sessions, ""},
		{paths.PHPLogs, ""},
		{paths.NginxLogs, "httpd_log_t"},
		{paths.Conf, "httpd_config_t"},
	} {
		if err := p.Labels.SELinuxPath(ctx, l.dir, l.typ); err != nil {
			return err
		}
	}
	return nil
}

// undo removes what this run created. The account is ours even if its UID
// was never read; then nothing has run as it yet. If a step fails the entry
// stays, so Remove can finish.
func (p Provisioner) undo(ctx context.Context, e Entry, paths Paths) error {
	ours, err := p.ownsAccount(e)
	if err != nil {
		ours = false // the lookup that failed may be what is undone
	}
	if ours {
		err = p.retire(ctx, e, paths)
	} else if err = p.handBack(ctx, paths); err == nil {
		err = sys.RemoveSystemUser(ctx, p.Runner, e.User)
	}
	if err != nil {
		return err
	}
	return RegistryAt(p.Root).Delete(e.Domain)
}

// handBack gives the site's files to root before its UID is freed, so that
// the next account to get that UID cannot read them. chown -R changes a
// symlink itself, never its target.
func (p Provisioner) handBack(ctx context.Context, paths Paths) error {
	if _, err := os.Lstat(paths.Base); errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	if err := sys.ChownR(ctx, p.Runner, paths.Base, "root", "root"); err != nil {
		return err
	}
	if fi, err := os.Lstat(paths.Code); err != nil || !fi.IsDir() {
		return nil
	}
	return p.chmod(ctx, "0700", paths.Code)
}

// ownsAccount reports whether the account named by e is still the one that was
// created for the site, not a later one of the same name.
func (p Provisioner) ownsAccount(e Entry) (bool, error) {
	if e.UID <= 0 {
		return false, nil
	}
	uid, _, err := p.lookup(e.User)
	var unknown user.UnknownUserError
	if errors.As(err, &unknown) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return uid == e.UID, nil
}

// pickUser returns a name that no account, group or site holds.
func (p Provisioner) pickUser(ctx context.Context, domain, wantUser string) (string, error) {
	names := []string{wantUser}
	if wantUser == "" {
		names = []string{DefaultUser(domain), HashedUser(domain)}
	}
	sites, err := RegistryAt(p.Root).List()
	if err != nil {
		return "", err
	}
next:
	for _, name := range names {
		for _, e := range sites {
			if e.User == name {
				continue next
			}
		}
		for _, c := range []sys.Cmd{
			{Name: "id", Args: []string{name}},
			{Name: "getent", Args: []string{"group", name}},
		} {
			_, err := p.Runner.Run(ctx, c)
			if err == nil {
				continue next
			}
			// Only an exit status means "no such name".
			var exit *sys.ExitError
			if !errors.As(err, &exit) {
				return "", err
			}
		}
		return name, nil
	}
	return "", fmt.Errorf("user name %s is already taken", names[len(names)-1])
}

// applyLayout creates the folder tree and sets its owners and modes. It works
// from the top down: once a parent is root's, the site cannot swap a child for
// a symlink. Only public_html is walked, and neither chown -R nor chmodTree
// follows the links the site may have put there.
func (p Provisioner) applyLayout(ctx context.Context, paths Paths, u string) error {
	for _, item := range []struct {
		path, owner, group, mode string
		fileMode                 string // set: apply to the whole tree
		isFile                   bool   // a file that need not exist
	}{
		{path: Home(p.Root), owner: "root", group: "root", mode: "0711"},
		{path: paths.Base, owner: "root", group: "root", mode: "0711"},
		{path: paths.Code, owner: u, group: WebUser, mode: "2750", fileMode: "0640"},
		{path: paths.Conf, owner: "root", group: u, mode: "0750"},
		{path: paths.NginxConf, owner: "root", group: u, mode: "0750"},
		{path: paths.PHPIni, owner: "root", group: u, mode: "0640", isFile: true},
		{path: paths.Logs, owner: "root", group: "root", mode: "0711"},
		{path: paths.NginxLogs, owner: "root", group: WebUser, mode: "0750"},
		{path: paths.PHPLogs, owner: u, group: u, mode: "0750"},
		{path: paths.Tmp, owner: u, group: WebUser, mode: "2700"},
		{path: paths.Sessions, owner: u, group: u, mode: "0700"},
	} {
		fi, err := os.Lstat(item.path)
		if errors.Is(err, fs.ErrNotExist) {
			if item.isFile {
				continue
			}
			if err := os.Mkdir(item.path, 0o700); err != nil {
				return err
			}
		} else if err != nil {
			return err
		} else if item.isFile && !fi.Mode().IsRegular() || !item.isFile && !fi.IsDir() {
			// chown and chmod would follow a symlink to wherever it points.
			return fmt.Errorf("%s is not what the site layout expects (%s)", item.path, fi.Mode().Type())
		}
		if item.fileMode != "" {
			if err = sys.ChownR(ctx, p.Runner, item.path, item.owner, item.group); err == nil {
				err = chmodModes(item.path, item.mode, item.fileMode)
			}
		} else if err = sys.Chown(ctx, p.Runner, item.path, item.owner, item.group); err == nil {
			err = p.chmod(ctx, item.mode, item.path)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// chmodModes is chmodTree with the modes written as in the layout.
func chmodModes(dir, dirMode, fileMode string) error {
	d, err := strconv.ParseUint(dirMode, 8, 32)
	if err != nil {
		return err
	}
	f, err := strconv.ParseUint(fileMode, 8, 32)
	if err != nil {
		return err
	}
	return chmodTree(dir, uint32(d), uint32(f))
}

func (p Provisioner) chmod(ctx context.Context, mode, path string) error {
	_, err := p.Runner.Run(ctx, sys.Cmd{Name: "chmod", Args: []string{mode, path}})
	return err
}

func (p Provisioner) lookup(name string) (int, int, error) {
	if p.Lookup != nil {
		return p.Lookup(name)
	}
	u, err := user.Lookup(name)
	if err != nil {
		return 0, 0, err
	}
	uid, err := strconv.Atoi(u.Uid)
	if err != nil {
		return 0, 0, err
	}
	gid, err := strconv.Atoi(u.Gid)
	return uid, gid, err
}

// EmptyDir removes what is in dir. Symlinks are removed, never followed.
func EmptyDir(dir string) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	entries, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return err
	}
	for _, e := range entries {
		if err := root.RemoveAll(e.Name()); err != nil {
			return err
		}
	}
	return nil
}

// checkNoCode refuses to hand files that are already there to a new user.
func checkNoCode(code string) error {
	fi, err := os.Lstat(code)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		return fmt.Errorf("%s is not a directory", code)
	}
	files, err := os.ReadDir(code)
	if err == nil && len(files) > 0 {
		err = fmt.Errorf("%s is not empty; move or delete its files first", code)
	}
	return err
}
