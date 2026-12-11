package helper

import (
	"archive/tar"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"meow/internal/core/hostlock"
	"meow/internal/core/isolation"
	"meow/internal/core/stack/db"
	"meow/internal/panel/helper/rpc"
)

// holdSite takes root's lifecycle lock for domain as op until the test ends
// or the returned release runs.
func holdSite(t *testing.T, root, domain, op string) func() {
	t.Helper()
	_, release, err := isolation.LockLifecycle(hostlock.WithOp(context.Background(), op), root, domain)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(release)
	return release
}

// siteHolder returns the op holding root's lifecycle lock for domain, or "".
func siteHolder(t *testing.T, root, domain string) string {
	t.Helper()
	_, release, err := isolation.LockLifecycleWithin(context.Background(), root, domain, 0)
	if err == nil {
		release()
		return ""
	}
	busy, ok := errors.AsType[*hostlock.BusyError](err)
	if !ok || busy.Holder == nil {
		t.Fatalf("probing the site lock: %v", err)
	}
	return busy.Holder.Op
}

// doFor runs a request with the given deadline; a site lock waits for up to
// the deadline minus 5s.
func doFor(s *Server, d time.Duration, action string, args any) rpc.Response {
	raw, _ := json.Marshal(args)
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	return s.Handle(ctx, rpc.Request{Action: action, Args: raw})
}

func TestSiteLockedActionsCoverTheirDomainActions(t *testing.T) {
	s, _ := newTestServer(t)
	for action := range domainLocked {
		if s.actions[action] == nil {
			t.Errorf("domainLocked names unknown action %q", action)
		}
	}
	for _, action := range []string{rpc.ActionNginxSnippetApply, rpc.ActionNginxSnippetRemove, rpc.ActionCronWrite, rpc.ActionSiteServing} {
		if !domainLocked[action] {
			t.Errorf("%s does not take the site lock", action)
		}
	}
	if domainLocked[rpc.ActionFSList] || domainLocked[rpc.ActionBackupRestore] {
		t.Fatal("fs.list and backup.restore must not be in domainLocked")
	}
}

func TestSiteLockWaitsBeforeTheMutex(t *testing.T) {
	f := newFileFix(t)
	root := f.s.cfg.Root
	holdSite(t, root, "a.com", "meow site add a.com")

	done := make(chan rpc.Response, 1)
	start := time.Now()
	go func() {
		done <- doFor(f.s, 6*time.Second, rpc.ActionNginxWriteVhost, rpc.VhostArgs{Domain: "a.com"})
	}()
	time.Sleep(100 * time.Millisecond)

	// Another site's action is not stuck behind the waiting request.
	t0 := time.Now()
	wantCode(t, do(f.s, rpc.ActionFSList, rpc.FileArgs{Domain: "example.com"}), "")
	if took := time.Since(t0); took > time.Second {
		t.Fatalf("fs.list for another site took %v while a.com was busy", took)
	}

	r := <-done
	wantBusyNaming(t, r, "meow site add a.com")
	if !strings.HasPrefix(r.Error.Message, "site a.com is being changed by ") {
		t.Fatalf("busy message %q", r.Error.Message)
	}
	if waited := time.Since(start); waited < 800*time.Millisecond {
		t.Fatalf("gave up after %v, want about 1s (deadline - 5s)", waited)
	}
}

func TestSiteLockReleasedMidWaitLetsTheWriteRun(t *testing.T) {
	f := newSiteFix(t)
	root := f.s.cfg.Root
	release := holdSite(t, root, "example.com", "meow site add example.com")

	var holder string
	f.fx.on = func(c call) ([]byte, error, bool) {
		if len(c) == 2 && c[0] == "nginx" && c[1] == "-t" {
			holder = siteHolder(t, root, "example.com")
		}
		return nil, nil, false
	}
	done := make(chan rpc.Response, 1)
	go func() {
		done <- doFor(f.s, 8*time.Second, rpc.ActionNginxWriteVhost, rpc.VhostArgs{Domain: "example.com"})
	}()
	time.Sleep(300 * time.Millisecond)
	release()

	wantCode(t, <-done, "")
	if want := "panel: " + rpc.ActionNginxWriteVhost + " example.com"; holder != want {
		t.Fatalf("vhost write ran with the site lock held by %q, want %q", holder, want)
	}
	if h := siteHolder(t, root, "example.com"); h != "" {
		t.Fatalf("site lock still held by %q after the request", h)
	}
}

func TestSiteLockRejectsAnInvalidDomain(t *testing.T) {
	s, _ := newTestServer(t)
	r := do(s, rpc.ActionCronWrite, rpc.CronWriteArgs{Domain: "../x"})
	wantCode(t, r, rpc.CodeInvalidArgs)
	if r.Error.Field != "domain" {
		t.Fatalf("field %q, want domain", r.Error.Field)
	}
}

func TestSiteCreateAndRemoveReenterTheSiteLock(t *testing.T) {
	f := newIsoFixture(t, true)
	// A self-deadlock would wait out the 1s site wait; a site lock taken
	// under s.mu would fail with a lock order error.
	wantCode(t, doFor(f.s, 6*time.Second, rpc.ActionSiteCreate, rpc.SiteCreateArgs{Domain: "a.example.com"}), "")
	wantCode(t, doFor(f.s, 6*time.Second, rpc.ActionCronWrite, rpc.CronWriteArgs{
		Domain: "a.example.com", PHP: "8.3",
		Entries: []rpc.CronEntry{{Schedule: "* * * * *", Kind: rpc.CronArtisan, Enabled: true}},
	}), "")
	wantCode(t, doFor(f.s, 6*time.Second, rpc.ActionSiteRemove, rpc.SiteRemoveArgs{
		Domain: "a.example.com", User: isolation.DefaultUser("a.example.com"),
	}), "")
	if h := siteHolder(t, f.root, "a.example.com"); h != "" {
		t.Fatalf("site lock still held by %q", h)
	}
}

func TestSiteLockUnderTheHelperMutexIsALockOrderError(t *testing.T) {
	root := t.TempDir()
	ctx := hostlock.MarkHelperMutex(context.Background())
	if _, _, err := isolation.LockLifecycle(ctx, root, "a.com"); !errors.Is(err, hostlock.ErrLockOrder) {
		t.Fatalf("site lock under the helper mutex: %v, want ErrLockOrder", err)
	}

	// An action outside domainLocked that reaches a site lock fails the same way.
	s, _ := newTestServer(t)
	var got error
	s.actions["test.site_lock"] = func(ctx context.Context, _ json.RawMessage) (any, error) {
		_, release, err := isolation.LockLifecycle(ctx, s.cfg.Root, "a.com")
		if err == nil {
			release()
		}
		got = err
		return struct{}{}, nil
	}
	wantCode(t, do(s, "test.site_lock", nil), "")
	if !errors.Is(got, hostlock.ErrLockOrder) {
		t.Fatalf("site lock inside a mutex-holding action: %v, want ErrLockOrder", got)
	}
}

func TestBackupRestoreTakesTheSiteLock(t *testing.T) {
	f := newBkFix(t)
	root := f.s.cfg.Root
	id := f.craft(t, []ent{{name: "site/a", typ: tar.TypeReg, body: "x"}})
	args := rpc.BackupRestoreArgs{ID: id, Files: true}

	release := holdSite(t, root, "example.com", "meow site rm example.com")
	wantBusyNaming(t, doWithin(f.s, rpc.ActionBackupRestore, args), "meow site rm example.com")
	release()

	// A serving change while the restore waited (State) does not refuse it.
	release = holdSite(t, root, "example.com", "panel: site.serving example.com")
	done := make(chan rpc.Response, 1)
	go func() { done <- doFor(f.s, 8*time.Second, rpc.ActionBackupRestore, args) }()
	time.Sleep(300 * time.Millisecond)
	if err := isolation.RegistryAt(root).Put(isolation.Entry{
		Domain: "example.com", ID: "00112233", User: "s_example_com",
		UID: os.Getuid(), GID: os.Getgid(), State: isolation.StateProvisioning,
	}); err != nil {
		t.Fatal(err)
	}
	release()
	wantCode(t, <-done, "")

	// A site replaced while the restore waited is refused.
	release = holdSite(t, root, "example.com", "meow site rm example.com")
	go func() { done <- doFor(f.s, 8*time.Second, rpc.ActionBackupRestore, args) }()
	time.Sleep(300 * time.Millisecond)
	if err := isolation.RegistryAt(root).Put(isolation.Entry{
		Domain: "example.com", ID: "44556677", User: "s_example_com",
		UID: 1, GID: 1, State: isolation.StateActive,
	}); err != nil {
		t.Fatal(err)
	}
	release()
	wantCode(t, <-done, rpc.CodeSiteIdentityChanged)
	if h := siteHolder(t, root, "example.com"); h != "" {
		t.Fatalf("site lock still held by %q", h)
	}
}

func TestSiteWaitStaysWithinTheRequestBudget(t *testing.T) {
	s, _ := newTestServer(t) // default Timeout: 60s
	within := func(d time.Duration) time.Duration {
		ctx, cancel := context.WithTimeout(context.Background(), d)
		defer cancel()
		return s.siteWait(ctx)
	}
	if got := s.siteWait(context.Background()); got != 55*time.Second {
		t.Fatalf("no deadline: %v, want 55s", got)
	}
	if got := within(time.Minute); got <= 54*time.Second || got > 55*time.Second {
		t.Fatalf("60s deadline: %v, want just under 55s", got)
	}
	if got := within(10 * time.Second); got <= 4*time.Second || got > 5*time.Second {
		t.Fatalf("10s deadline: %v, want just under 5s", got)
	}
	if got := within(2 * time.Second); got != 0 {
		t.Fatalf("2s deadline: %v, want 0", got)
	}
	// cert.issue/renew and backup.restore get long deadlines for their work;
	// the site wait stays within the default budget.
	if got := within(s.timeout(rpc.ActionCertIssue)); got != 55*time.Second {
		t.Fatalf("ACME deadline %v: %v, want 55s", s.timeout(rpc.ActionCertIssue), got)
	}
	if got := within(s.timeout(rpc.ActionBackupRestore)); got != 55*time.Second {
		t.Fatalf("backup deadline %v: %v, want 55s", s.timeout(rpc.ActionBackupRestore), got)
	}
}

func TestBusySiteOnCertIssueAnswersWithinTheRequestBudget(t *testing.T) {
	s, fx := newTestServer(t)
	s.cfg.Timeout = 6 * time.Second // site wait: 1s
	holdSite(t, s.cfg.Root, "a.com", "meow site ssl a.com")

	start := time.Now()
	r := doFor(s, s.timeout(rpc.ActionCertIssue), rpc.ActionCertIssue, rpc.CertIssueArgs{Domain: "a.com"})
	wantBusyNaming(t, r, "meow site ssl a.com")
	if took := time.Since(start); took > s.cfg.Timeout {
		t.Fatalf("busy cert.issue answered after %v, past the %v request budget", took, s.cfg.Timeout)
	}
	if len(fx.calls) != 0 {
		t.Fatalf("ran commands without the site lock: %v", fx.calls)
	}
}

// site.database waits for the site database lock only within the request
// budget and answers busy naming the holder, not a db client timeout.
func TestSiteDatabaseAnswersBusyWhileTheSiteDBLockIsHeld(t *testing.T) {
	f := newToolFix(t, func(c *Config) { c.Root = t.TempDir() })
	const key = "ABCDEFGHIJKLMNOPQRSTUVWXYZ"
	if err := isolation.RegistryAt(f.s.cfg.Root).Put(isolation.Entry{
		Domain: "a.com", ID: "00112233", User: "s_a_com", CreationKey: key,
		UID: os.Getuid(), GID: os.Getgid(), State: isolation.StateActive,
	}); err != nil {
		t.Fatal(err)
	}
	_, release, err := db.LockSiteCredentials(hostlock.WithOp(context.Background(), "meow site add a.com"), f.store.Path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(release)

	start := time.Now()
	r := doFor(f.s, 6*time.Second, rpc.ActionSiteDatabase, rpc.SiteDatabaseArgs{Domain: "a.com", CreationKey: key})
	wantBusyNaming(t, r, "meow site add a.com")
	if took := time.Since(start); took > 5*time.Second {
		t.Fatalf("busy site.database answered after %v, past the request budget", took)
	}
	if len(f.exec.calls) != 0 {
		t.Fatalf("ran database commands without the site database lock: %v", f.exec.calls)
	}

	// Once released, the request provisions with the lock it took.
	release()
	wantCode(t, doFor(f.s, 6*time.Second, rpc.ActionSiteDatabase, rpc.SiteDatabaseArgs{Domain: "a.com", CreationKey: key}), "")
}

// dbuser.set_password takes the site database lock through the db module and
// answers busy naming the holder, not a hang.
func TestDBUserSetPasswordAnswersBusyWhileTheSiteDBLockIsHeld(t *testing.T) {
	owned := filepath.Join(t.TempDir(), "state.db")
	if err := db.SaveOwned(owned, db.Owned{Users: []string{"app@localhost"}}); err != nil {
		t.Fatal(err)
	}
	f := newToolFix(t, func(c *Config) { c.OwnedFile = owned })
	_, release, err := db.LockSiteCredentials(hostlock.WithOp(context.Background(), "meow site add a.com"), f.store.Path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(release)

	args := rpc.DBUserArgs{User: "app", Host: "localhost", Password: "S3cret-Pa55word!"}
	start := time.Now()
	r := doFor(f.s, 6*time.Second, rpc.ActionDBUserSetPassword, args)
	wantBusyNaming(t, r, "meow site add a.com")
	if took := time.Since(start); took > 5*time.Second {
		t.Fatalf("busy dbuser.set_password answered after %v, past the request budget", took)
	}
	if len(f.exec.calls) != 0 {
		t.Fatalf("ran database commands without the site database lock: %v", f.exec.calls)
	}

	release()
	wantCode(t, doFor(f.s, 6*time.Second, rpc.ActionDBUserSetPassword, args), "")
}
