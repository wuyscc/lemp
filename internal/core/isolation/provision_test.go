package isolation

import (
	"context"
	"crypto/rand"
	"errors"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"meow/internal/core/sys"
)

const testDomain = "a.example.com"

// fakeHost is a sys.Fake that also remembers which accounts exist, so id,
// getent, useradd and userdel answer like a real host.
type fakeHost struct {
	*sys.Fake
	root     string
	accounts map[string]int
	groups   map[string]bool
	labels   []string
	labelErr error
	onLabel  func()
}

func newFakeHost(t *testing.T) *fakeHost {
	return &fakeHost{Fake: sys.NewFake(), root: t.TempDir(), accounts: map[string]int{}, groups: map[string]bool{}}
}

func (h *fakeHost) Run(ctx context.Context, c sys.Cmd) (sys.Result, error) {
	if err := ctx.Err(); err != nil {
		return sys.Result{}, err
	}
	res, err := h.Fake.Run(ctx, c)
	if err != nil {
		return res, err
	}
	name := ""
	if len(c.Args) > 0 {
		name = c.Args[len(c.Args)-1]
	}
	missing := &sys.ExitError{Cmd: c, Code: 1}
	switch c.Name {
	case "id":
		if _, ok := h.accounts[name]; !ok {
			return res, missing
		}
	case "getent":
		if !h.groups[name] {
			return res, missing
		}
	case "useradd":
		if _, ok := h.accounts[name]; ok {
			return res, &sys.ExitError{Cmd: c, Code: 9}
		}
		h.accounts[name], h.groups[name] = 990, true
	case "userdel":
		delete(h.accounts, name)
		delete(h.groups, name)
	}
	return res, nil
}

func (h *fakeHost) SELinuxPath(_ context.Context, dir, typ string) error {
	h.labels = append(h.labels, dir+"="+typ)
	if h.onLabel != nil {
		h.onLabel()
	}
	return h.labelErr
}

func (h *fakeHost) lookup(name string) (int, int, error) {
	uid, ok := h.accounts[name]
	if !ok {
		return 0, 0, user.UnknownUserError(name)
	}
	return uid, uid + 1, nil
}

func (h *fakeHost) provisioner() Provisioner {
	return Provisioner{Runner: h, Root: h.root, Labels: h, Lookup: h.lookup}
}

func (h *fakeHost) paths(t *testing.T) Paths {
	t.Helper()
	p, err := PathsFor(h.root, testDomain)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// ran reports whether some command line starts with prefix.
func (h *fakeHost) ran(prefix string) bool {
	return slices.ContainsFunc(h.Lines(), func(l string) bool { return strings.HasPrefix(l, prefix) })
}

func (h *fakeHost) since(n int) []string { return h.Lines()[n:] }

func (h *fakeHost) provision(t *testing.T) (Entry, Paths) {
	t.Helper()
	e, p, err := h.provisioner().Provision(context.Background(), testDomain, "")
	if err != nil {
		t.Fatal(err)
	}
	return e, p
}

func assertNotRegistered(t *testing.T, root string) {
	t.Helper()
	if e, ok, err := RegistryAt(root).Get(testDomain); err != nil || ok {
		t.Errorf("registry still holds %+v (err %v)", e, err)
	}
}

func assertLines(t *testing.T, got, want []string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("commands:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// layoutLines is the layout table as command lines.
func layoutLines(root string, p Paths, u string) []string {
	own := func(owner, mode, path string) []string {
		return []string{"chown " + owner + " " + path, "chmod " + mode + " " + path}
	}
	return slices.Concat(
		own("root:root", "0711", Home(root)),
		own("root:root", "0711", p.Base),
		[]string{
			"chown -R " + u + ":meow-web " + p.Code,
		},
		own("root:"+u, "0750", p.Conf),
		own("root:"+u, "0750", p.NginxConf),
		own("root:root", "0711", p.Logs),
		own("root:meow-web", "0750", p.NginxLogs),
		own(u+":"+u, "0750", p.PHPLogs),
		own(u+":meow-web", "2700", p.Tmp),
		own(u+":"+u, "0700", p.Sessions),
	)
}

func TestProvision(t *testing.T) {
	h := newFakeHost(t)
	e, p := h.provision(t)

	const u = "s_a_example_com_e6d88828f9"
	if e.Domain != testDomain || e.User != u || e.UID != 990 || e.GID != 991 || e.State != StateProvisioning || len(e.ID) != 8 {
		t.Errorf("entry = %+v", e)
	}
	if got, ok, err := RegistryAt(h.root).Get(testDomain); err != nil || !ok || got != e {
		t.Errorf("registry = %+v, %v, %v", got, ok, err)
	}
	if p != h.paths(t) {
		t.Errorf("paths = %+v", p)
	}
	for _, dir := range []string{p.Base, p.Code, p.Conf, p.NginxConf, p.Logs, p.NginxLogs, p.PHPLogs, p.Tmp, p.Sessions} {
		if fi, err := os.Lstat(dir); err != nil || !fi.IsDir() {
			t.Errorf("%s is not a directory: %v", dir, err)
		}
	}
	assertLines(t, h.Lines(), append([]string{
		"id " + u,
		"getent group " + u,
		"useradd --system --user-group --home-dir " + p.Base + " --no-create-home --shell /usr/sbin/nologin " + u,
	}, append(layoutLines(h.root, p, u), "chown -R "+u+":"+u+" "+p.PHPLogs)...))
	assertLines(t, h.labels, []string{
		p.Code + "=", p.Tmp + "=", p.Sessions + "=", p.PHPLogs + "=",
		p.NginxLogs + "=httpd_log_t", p.Conf + "=httpd_config_t",
	})
}

func TestProvisionWithoutLabeler(t *testing.T) {
	h := newFakeHost(t)
	pr := h.provisioner()
	pr.Labels = nil
	if _, _, err := pr.Provision(context.Background(), testDomain, "shop"); err != nil {
		t.Fatal(err)
	}
	if _, ok := h.accounts["shop"]; !ok {
		t.Error("chosen user was not created")
	}
}

func TestProvisionRefusesATakenChosenName(t *testing.T) {
	for name, take := range map[string]func(*testing.T, *fakeHost){
		"account": func(_ *testing.T, h *fakeHost) { h.accounts["shop"] = 33 },
		"group":   func(_ *testing.T, h *fakeHost) { h.groups["shop"] = true },
		"registry": func(t *testing.T, h *fakeHost) {
			other := entry("b.com")
			other.User = "shop"
			if err := RegistryAt(h.root).Put(other); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := newFakeHost(t)
			take(t, h)
			if _, _, err := h.provisioner().Provision(context.Background(), testDomain, "shop"); err == nil {
				t.Fatal("Provision succeeded")
			}
			for _, bad := range []string{"useradd", "userdel", "chown", "chmod"} {
				if h.ran(bad) {
					t.Errorf("ran %s: %v", bad, h.Lines())
				}
			}
			assertNotRegistered(t, h.root)
		})
	}
}

func TestProvisionRefusesAnInvalidName(t *testing.T) {
	for _, name := range []string{"root", "meow-web", "Shop", "-R"} {
		h := newFakeHost(t)
		if _, _, err := h.provisioner().Provision(context.Background(), testDomain, name); err == nil {
			t.Errorf("Provision accepted %q", name)
		}
		if len(h.Lines()) != 0 {
			t.Errorf("%q ran %v", name, h.Lines())
		}
	}
}

// A name that cannot be checked must not be assumed free.
func TestProvisionStopsWhenTheNameCheckCannotRun(t *testing.T) {
	h := newFakeHost(t)
	h.On("getent group s_a_example_com_e6d88828f9", sys.Result{}, errors.New("no getent"))
	if _, _, err := h.provisioner().Provision(context.Background(), testDomain, ""); err == nil {
		t.Fatal("Provision succeeded")
	}
	if h.ran("useradd") {
		t.Error("ran useradd")
	}
}

func TestProvisionHashesATakenDefaultName(t *testing.T) {
	h := newFakeHost(t)
	h.accounts["s_a_example_com_e6d88828f9"] = 33
	e, _ := h.provision(t)
	if e.User != HashedUser(testDomain) {
		t.Errorf("user = %q, want %q", e.User, HashedUser(testDomain))
	}
	if h.accounts["s_a_example_com_e6d88828f9"] != 33 {
		t.Error("the existing account was touched")
	}

	h = newFakeHost(t)
	for i := range 8 {
		h.accounts[hashedUser(testDomain, i)] = 33 + i
	}
	if _, _, err := h.provisioner().Provision(context.Background(), testDomain, ""); err == nil {
		t.Fatal("Provision succeeded with all candidates taken")
	}
	if h.ran("useradd") || h.ran("userdel") {
		t.Errorf("accounts were changed: %v", h.Lines())
	}
}

func TestProvisionRefusesAnActiveSite(t *testing.T) {
	h := newFakeHost(t)
	h.provision(t)
	if err := h.provisioner().Activate(testDomain); err != nil {
		t.Fatal(err)
	}
	n := len(h.Lines())
	if _, _, err := h.provisioner().Provision(context.Background(), testDomain, ""); err == nil {
		t.Fatal("Provision succeeded")
	}
	assertLines(t, h.since(n), []string{})
}

func TestProvisionNeedsAnEmptyCodeDirectory(t *testing.T) {
	h := newFakeHost(t)
	p := h.paths(t)
	if err := os.MkdirAll(p.Code, 0o755); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(p.Code, "index.php")
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	_, _, err := h.provisioner().Provision(context.Background(), testDomain, "")
	if err == nil {
		t.Fatal("Provision took over existing files")
	}
	if !strings.Contains(err.Error(), "move or delete") {
		t.Errorf("error %q does not say what to do", err)
	}
	assertLines(t, h.Lines(), []string{})
	assertNotRegistered(t, h.root)

	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	h.provision(t)
}

// A run that was killed leaves a "provisioning" entry behind.
func TestProvisionAgainAfterAnInterruptedRun(t *testing.T) {
	h := newFakeHost(t)
	h.provision(t)
	n := len(h.Lines())
	e, _ := h.provision(t)
	if e.User != "s_a_example_com_e6d88828f9" {
		t.Errorf("user = %q, want the default again", e.User)
	}
	if !slices.Contains(h.since(n), "userdel s_a_example_com_e6d88828f9") {
		t.Errorf("the leftover account was not removed: %v", h.since(n))
	}
}

func TestProvisionUndoesAFailure(t *testing.T) {
	const u = "s_a_example_com_e6d88828f9"
	for name, broken := range map[string]func(*testing.T, *fakeHost, *Provisioner){
		"chown": func(t *testing.T, h *fakeHost, _ *Provisioner) {
			h.On("chown "+u+":"+u+" "+h.paths(t).Sessions, sys.Result{}, errors.New("boom"))
		},
		"label": func(_ *testing.T, h *fakeHost, _ *Provisioner) { h.labelErr = errors.New("boom") },
		"lookup": func(_ *testing.T, _ *fakeHost, p *Provisioner) {
			p.Lookup = func(string) (int, int, error) { return 0, 0, errors.New("boom") }
		},
		"root uid": func(_ *testing.T, _ *fakeHost, p *Provisioner) {
			p.Lookup = func(string) (int, int, error) { return 0, 0, nil }
		},
		"planted symlink": func(t *testing.T, h *fakeHost, _ *Provisioner) {
			p := h.paths(t)
			if err := os.MkdirAll(p.Base, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(t.TempDir(), p.Tmp); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := newFakeHost(t)
			pr := h.provisioner()
			broken(t, h, &pr)
			if _, _, err := pr.Provision(context.Background(), testDomain, ""); err == nil {
				t.Fatal("Provision succeeded")
			}
			p := h.paths(t)
			// Files go back to root before the UID is freed for reuse.
			back := slices.Index(h.Lines(), "chown -R root:root "+p.Base)
			del := slices.Index(h.Lines(), "userdel "+u)
			if del < 0 || back > del || (back < 0 && name != "lookup" && name != "root uid") {
				t.Errorf("undo is wrong:\n%s", strings.Join(h.Lines(), "\n"))
			}
			assertNotRegistered(t, h.root)
		})
	}
}

func TestProvisionRetryAfterAFailure(t *testing.T) {
	h := newFakeHost(t)
	h.labelErr = errors.New("boom")
	if _, _, err := h.provisioner().Provision(context.Background(), testDomain, ""); err == nil {
		t.Fatal("Provision succeeded")
	}
	h.labelErr = nil
	if e, _ := h.provision(t); e.User != "s_a_example_com_e6d88828f9" {
		t.Errorf("user = %q", e.User)
	}
}

func TestProvisionUndoesAfterCancel(t *testing.T) {
	h := newFakeHost(t)
	ctx, cancel := context.WithCancel(context.Background())
	h.onLabel, h.labelErr = cancel, context.Canceled
	if _, _, err := h.provisioner().Provision(ctx, testDomain, ""); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	if len(h.accounts) != 0 {
		t.Errorf("account left behind: %v", h.accounts)
	}
	assertNotRegistered(t, h.root)
}

func TestProvisionFailingUseraddDeletesNoAccount(t *testing.T) {
	h := newFakeHost(t)
	p := h.paths(t)
	cmd := "useradd --system --user-group --home-dir " + p.Base + " --no-create-home --shell /usr/sbin/nologin shop"
	const diagnostic = "useradd: cannot lock /etc/passwd; try again later."
	h.On(cmd, sys.Result{Stderr: []byte(strings.Repeat("x", 5000) + "\n" + diagnostic)}, errors.New("exit status 1"))
	if _, _, err := h.provisioner().Provision(context.Background(), testDomain, "shop"); err == nil || !strings.Contains(err.Error(), diagnostic) || len(err.Error()) > 4200 {
		t.Fatalf("expected bounded useradd stderr, got %v", err)
	}
	if h.ran("userdel") || h.ran("chown") {
		t.Errorf("commands: %v", h.Lines())
	}
	assertNotRegistered(t, h.root)
	h.On(cmd, sys.Result{}, nil)
	if e, _, err := h.provisioner().Provision(context.Background(), testDomain, "shop"); err != nil || e.User != "shop" {
		t.Fatalf("retry = %+v, %v", e, err)
	}
}

// The name can be taken between the check and useradd. That account is not
// ours to adopt, and so not ours to delete.
func TestProvisionDoesNotAdoptAnAccountMadeMeanwhile(t *testing.T) {
	h := newFakeHost(t)
	pr := h.provisioner()
	pr.Runner = sys.RunnerFunc(func(ctx context.Context, c sys.Cmd) (sys.Result, error) {
		res, err := h.Run(ctx, c)
		if c.Name == "getent" {
			h.accounts["shop"] = 33
		}
		return res, err
	})
	if _, _, err := pr.Provision(context.Background(), testDomain, "shop"); err == nil {
		t.Fatal("Provision adopted an existing account")
	}
	if h.accounts["shop"] != 33 || h.ran("userdel") || h.ran("chown") {
		t.Errorf("the account was touched: %v", h.Lines())
	}
	assertNotRegistered(t, h.root)
}

// A removed site leaves its temporary files and sessions behind, and the next
// site of the domain must not inherit them.
func TestProvisionEmptiesTmpAndSessions(t *testing.T) {
	h := newFakeHost(t)
	p := h.paths(t)
	outside := t.TempDir()
	secret := filepath.Join(outside, "secret")
	if err := os.WriteFile(secret, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{p.Tmp, p.Sessions} {
		if err := os.MkdirAll(filepath.Join(dir, "sub"), 0o755); err != nil {
			t.Fatal(err)
		}
		for _, file := range []string{"sess_1", ".hidden", "sub/deep"} {
			if err := os.WriteFile(filepath.Join(dir, file), nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		for link, target := range map[string]string{"dirlink": outside, "filelink": secret, "sub/nested": outside} {
			if err := os.Symlink(target, filepath.Join(dir, link)); err != nil {
				t.Fatal(err)
			}
		}
	}
	h.provision(t)
	assertEmptyDir(t, p.Tmp)
	assertEmptyDir(t, p.Sessions)
	if _, err := os.Stat(secret); err != nil {
		t.Errorf("a symlink was followed: %v", err)
	}

	// Repair runs on a live site, whose sessions must survive.
	live := filepath.Join(p.Sessions, "sess_live")
	if err := os.WriteFile(live, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := h.provisioner().Repair(context.Background(), testDomain); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(live); err != nil {
		t.Errorf("Repair removed a session: %v", err)
	}
}

// An account that could not be deleted stays on record, so it can be removed
// later.
func TestProvisionKeepsTheEntryWhenUndoCannotDeleteTheAccount(t *testing.T) {
	h := newFakeHost(t)
	h.labelErr = errors.New("label boom")
	h.On("userdel s_a_example_com_e6d88828f9", sys.Result{}, errors.New("userdel boom"))
	_, _, err := h.provisioner().Provision(context.Background(), testDomain, "")
	if err == nil || !strings.Contains(err.Error(), "label boom") || !strings.Contains(err.Error(), "userdel boom") {
		t.Fatalf("err = %v", err)
	}
	if e, ok, err := RegistryAt(h.root).Get(testDomain); err != nil || !ok || e.UID != 990 || e.State != StateProvisioning {
		t.Errorf("registry = %+v, %v, %v", e, ok, err)
	}
}

func TestActivate(t *testing.T) {
	h := newFakeHost(t)
	if err := h.provisioner().Activate(testDomain); err == nil {
		t.Error("Activate accepted an unknown site")
	}
	e, _ := h.provision(t)
	if err := h.provisioner().Activate(testDomain); err != nil {
		t.Fatal(err)
	}
	e.State = StateActive
	if got, _, err := RegistryAt(h.root).Get(testDomain); err != nil || got != e {
		t.Errorf("registry = %+v, %v", got, err)
	}
}

func TestRepair(t *testing.T) {
	h := newFakeHost(t)
	if err := h.provisioner().Repair(context.Background(), testDomain); err == nil {
		t.Error("Repair accepted an unknown site")
	}
	assertLines(t, h.Lines(), []string{})

	e, p := h.provision(t)
	if err := os.WriteFile(p.PHPIni, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(p.Tmp); err != nil {
		t.Fatal(err)
	}
	n, labelled := len(h.Lines()), len(h.labels)
	if err := h.provisioner().Repair(context.Background(), testDomain); err != nil {
		t.Fatal(err)
	}
	want := layoutLines(h.root, p, e.User)
	i := slices.Index(want, "chmod 0750 "+p.NginxConf) + 1
	want = slices.Insert(want, i, "chown root:"+e.User+" "+p.PHPIni, "chmod 0640 "+p.PHPIni)
	assertLines(t, h.since(n), want)
	if _, err := os.Stat(p.Tmp); err != nil {
		t.Errorf("missing directory was not recreated: %v", err)
	}
	if len(h.labels) != labelled {
		t.Errorf("Repair relabelled: %v", h.labels[labelled:])
	}
}

func TestRepairRefusesAnAccountThatIsNotTheSites(t *testing.T) {
	for name, change := range map[string]func(*fakeHost, string){
		"another uid": func(h *fakeHost, u string) { h.accounts[u] = 1500 },
		"gone":        func(h *fakeHost, u string) { delete(h.accounts, u) },
	} {
		t.Run(name, func(t *testing.T) {
			h := newFakeHost(t)
			e, _ := h.provision(t)
			change(h, e.User)
			n := len(h.Lines())
			if err := h.provisioner().Repair(context.Background(), testDomain); err == nil {
				t.Fatal("Repair succeeded")
			}
			assertLines(t, h.since(n), []string{})
		})
	}
}

// chown and chmod follow a symlink named on the command line, so root must not
// name one.
func TestRepairRefusesASymlinkInTheLayout(t *testing.T) {
	for name, pick := range map[string]func(Paths) string{
		"base":        func(p Paths) string { return p.Base },
		"public_html": func(p Paths) string { return p.Code },
		"tmp":         func(p Paths) string { return p.Tmp },
		"php.ini":     func(p Paths) string { return p.PHPIni },
	} {
		t.Run(name, func(t *testing.T) {
			h := newFakeHost(t)
			_, p := h.provision(t)
			path := pick(p)
			if err := os.RemoveAll(path); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(t.TempDir(), path); err != nil {
				t.Fatal(err)
			}
			n := len(h.Lines())
			if err := h.provisioner().Repair(context.Background(), testDomain); err == nil {
				t.Fatal("Repair succeeded")
			}
			for _, line := range h.since(n) {
				if strings.HasSuffix(line, " "+path) {
					t.Errorf("ran %q on a symlink", line)
				}
			}
		})
	}
}

func TestRemove(t *testing.T) {
	h := newFakeHost(t)
	e, p := h.provision(t)
	file := filepath.Join(p.Code, "index.php")
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	n := len(h.Lines())
	if err := h.provisioner().Remove(context.Background(), testDomain); err != nil {
		t.Fatal(err)
	}
	assertLines(t, h.since(n), []string{
		`sh -c [ "$(id -u)" = "$1" ] && kill -9 -1 sh 990`,
		"chown -R root:root " + p.Base,
		"chmod 0700 " + p.Code,
		"id " + e.User,
		"userdel " + e.User,
	})
	assertNotRegistered(t, h.root)
	if _, err := os.Stat(file); err != nil {
		t.Errorf("site files were not kept: %v", err)
	}
}

func TestRemoveKeepsAnAccountThatIsNotTheSites(t *testing.T) {
	for name, change := range map[string]func(*testing.T, *fakeHost, Entry){
		"another uid": func(_ *testing.T, h *fakeHost, e Entry) { h.accounts[e.User] = 1500 },
		"gone":        func(_ *testing.T, h *fakeHost, e Entry) { delete(h.accounts, e.User) },
		"uid never recorded": func(t *testing.T, h *fakeHost, e Entry) {
			e.UID = 0
			if err := RegistryAt(h.root).Put(e); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := newFakeHost(t)
			e, _ := h.provision(t)
			change(t, h, e)
			if err := h.provisioner().Remove(context.Background(), testDomain); err != nil {
				t.Fatal(err)
			}
			if h.ran("userdel") {
				t.Errorf("ran userdel: %v", h.Lines())
			}
			assertNotRegistered(t, h.root)
		})
	}
}

// Anything that fails keeps the entry, so Remove can be run again.
func TestRemoveFailureKeepsTheEntry(t *testing.T) {
	for name, broken := range map[string]func(*fakeHost, Paths, *Provisioner){
		"chown": func(h *fakeHost, p Paths, _ *Provisioner) {
			h.On("chown -R root:root "+p.Base, sys.Result{}, errors.New("boom"))
		},
		"chmod": func(h *fakeHost, p Paths, _ *Provisioner) {
			h.On("chmod 0700 "+p.Code, sys.Result{}, errors.New("boom"))
		},
		"lookup": func(_ *fakeHost, _ Paths, pr *Provisioner) {
			pr.Lookup = func(string) (int, int, error) { return 0, 0, errors.New("boom") }
		},
		"userdel": func(h *fakeHost, _ Paths, _ *Provisioner) {
			h.On("userdel s_a_example_com_e6d88828f9", sys.Result{}, errors.New("boom"))
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := newFakeHost(t)
			_, p := h.provision(t)
			pr := h.provisioner()
			broken(h, p, &pr)
			if err := pr.Remove(context.Background(), testDomain); err == nil {
				t.Fatal("Remove succeeded")
			}
			if name != "userdel" && h.ran("userdel") {
				t.Error("ran userdel")
			}
			if _, ok, err := RegistryAt(h.root).Get(testDomain); err != nil || !ok {
				t.Errorf("entry was dropped: %v", err)
			}
		})
	}
}

func TestRemoveOfAnUnknownSiteDoesNothing(t *testing.T) {
	h := newFakeHost(t)
	if err := h.provisioner().Remove(context.Background(), testDomain); err != nil {
		t.Fatal(err)
	}
	assertLines(t, h.Lines(), []string{})
	assertEmptyDir(t, h.root)
}

func TestRemoveAfterTheFilesAreGone(t *testing.T) {
	h := newFakeHost(t)
	_, p := h.provision(t)
	if err := os.RemoveAll(p.Base); err != nil {
		t.Fatal(err)
	}
	n := len(h.Lines())
	if err := h.provisioner().Remove(context.Background(), testDomain); err != nil {
		t.Fatal(err)
	}
	assertLines(t, h.since(n), []string{`sh -c [ "$(id -u)" = "$1" ] && kill -9 -1 sh 990`, "id s_a_example_com_e6d88828f9", "userdel s_a_example_com_e6d88828f9"})
	assertNotRegistered(t, h.root)
}

func TestProvisionForCreationTypedSentinels(t *testing.T) {
	t.Run("site files exist", func(t *testing.T) {
		h := newFakeHost(t)
		paths, err := PathsFor(h.root, testDomain)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(paths.Code, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(paths.Code, "index.php"), []byte("<?php"), 0o644); err != nil {
			t.Fatal(err)
		}
		_, _, err = h.provisioner().ProvisionForCreation(context.Background(), testDomain, "", "")
		if !errors.Is(err, ErrSiteFilesExist) {
			t.Fatalf("err = %v, want ErrSiteFilesExist", err)
		}
	})

	t.Run("user already taken on system", func(t *testing.T) {
		h := newFakeHost(t)
		h.accounts["taken"] = 1000
		_, _, err := h.provisioner().ProvisionForCreation(context.Background(), testDomain, "taken", "")
		if !errors.Is(err, ErrUserTaken) {
			t.Fatalf("err = %v, want ErrUserTaken", err)
		}
	})

	t.Run("user already taken by useradd race", func(t *testing.T) {
		h := newFakeHost(t)
		paths, err := PathsFor(h.root, testDomain)
		if err != nil {
			t.Fatal(err)
		}
		h.On("useradd --system --user-group --home-dir "+paths.Base+" --no-create-home --shell /usr/sbin/nologin shop", sys.Result{ExitCode: 9}, &sys.ExitError{Code: 9})
		_, _, err = h.provisioner().ProvisionForCreation(context.Background(), testDomain, "shop", "")
		if !errors.Is(err, ErrUserTaken) {
			t.Fatalf("err = %v, want ErrUserTaken", err)
		}
	})

	t.Run("prepared with different user", func(t *testing.T) {
		h := newFakeHost(t)
		key := rand.Text()
		if _, _, err := h.provisioner().ProvisionForCreation(context.Background(), testDomain, "shop", key); err != nil {
			t.Fatal(err)
		}
		if err := h.provisioner().Activate(testDomain); err != nil {
			t.Fatal(err)
		}
		_, _, err := h.provisioner().ProvisionForCreation(context.Background(), testDomain, "other", key)
		if !errors.Is(err, ErrUserMismatch) {
			t.Fatalf("err = %v, want ErrUserMismatch", err)
		}
	})
}
