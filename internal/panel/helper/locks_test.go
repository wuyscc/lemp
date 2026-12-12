package helper

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"meow/internal/core/hostlock"
	"meow/internal/core/stack/db"
	"meow/internal/panel/helper/rpc"
)

// TestLockDecisionForEveryAction makes each action's site lock an explicit
// decision: a new action fails here until it is listed, either as taking the
// site lock in Handle or with the reason it does not.
func TestLockDecisionForEveryAction(t *testing.T) {
	const locked = "site lock in Handle"
	const (
		readOnly   = "reads only"
		hostWide   = "changes host-wide config, no one site; transactions take the config lock"
		dbAccount  = "changes database server objects, not a site; dbuser.set_password takes the site DB lock in the db module"
		files      = "edits site files as the site user, not its serving or account state"
		job        = "starts or reads a background job, which takes its own locks with the job waits"
		backupHost = "backup archives and remotes, not a site's serving state"
	)
	decisions := map[string]string{
		rpc.ActionNginxWriteVhost:    locked,
		rpc.ActionNginxDeleteVhost:   locked,
		rpc.ActionNginxSnippetApply:  locked,
		rpc.ActionNginxSnippetRemove: locked,
		rpc.ActionSiteServing:        locked,
		rpc.ActionPHPWritePool:       locked,
		rpc.ActionPHPDeletePool:      locked,
		rpc.ActionCertIssue:          locked,
		rpc.ActionCertRenew:          locked,
		rpc.ActionCertUpload:         locked,
		rpc.ActionCertRemove:         locked,
		rpc.ActionCronWrite:          locked,
		rpc.ActionSiteCreate:         locked,
		rpc.ActionSiteRemove:         locked,
		rpc.ActionSiteDatabase:       locked,

		rpc.ActionBackupRestore: "long-running: takes the site lock itself after resolving the domain from the archive",

		rpc.ActionSvcControl:      "takes the config lock for reload/restart of a config unit",
		rpc.ActionSvcTest:         "takes the config lock",
		rpc.ActionNginxTestReload: "takes the config lock",
		rpc.ActionFSWriteAtomic:   hostWide,
		rpc.ActionNginxFileSave:   "edits one nginx file in a transaction; no site lock (ADR 0001 follow-up d)",
		rpc.ActionNginxFileList:   readOnly,
		rpc.ActionNginxFileRead:   readOnly,
		rpc.ActionNginxFileTest:   "tests a candidate file without saving it",

		rpc.ActionNginxSnippetList:    readOnly,
		rpc.ActionNginxSnippetPreview: readOnly,
		rpc.ActionSiteIdentity:        readOnly,
		rpc.ActionSiteWWW:             readOnly,
		rpc.ActionSiteLinkedDatabase:  readOnly,
		rpc.ActionTimezoneGet:         readOnly,
		rpc.ActionTimezoneSet:         hostWide,
		rpc.ActionSiteScan:            readOnly,

		rpc.ActionPHPWriteIni:   hostWide,
		rpc.ActionPHPExtList:    readOnly,
		rpc.ActionPHPPackages:   readOnly,
		rpc.ActionPackageStatus: readOnly,
		rpc.ActionPackageCheck:  readOnly,

		rpc.ActionPackageSystem:      readOnly,
		rpc.ActionPackageSystemCheck: "refreshes repository metadata and the package cache leaf lock; changes no site",
		rpc.ActionPackageUpgrade:     "starts a host-wide job that takes the install lock fail fast, then the config lock only for the nginx/PHP-FPM reloads; no one site",
		rpc.ActionPHPExtAdd:          job,
		rpc.ActionPHPExtRemove:       job,
		rpc.ActionPHPLegacy:          readOnly,
		rpc.ActionPHPList:            readOnly,
		rpc.ActionPHPInstall:         job,
		rpc.ActionPHPRemove:          job,
		rpc.ActionPHPDefault:         hostWide,

		rpc.ActionDBCreate:          dbAccount,
		rpc.ActionDBDrop:            dbAccount,
		rpc.ActionDBUserCreate:      dbAccount,
		rpc.ActionDBUserSetPassword: dbAccount,
		rpc.ActionDBUserDrop:        dbAccount,
		rpc.ActionDBGrantSet:        dbAccount,
		rpc.ActionDBGrantRevoke:     dbAccount,
		rpc.ActionDBList:            readOnly,
		rpc.ActionDBAdopt:           dbAccount,

		rpc.ActionCertGet:  readOnly,
		rpc.ActionCertList: readOnly,
		rpc.ActionLogList:  readOnly,
		rpc.ActionLogTail:  readOnly,

		rpc.ActionFSList:   readOnly,
		rpc.ActionFSRead:   readOnly,
		rpc.ActionFSWrite:  files,
		rpc.ActionFSMkdir:  files,
		rpc.ActionFSDelete: files,
		rpc.ActionFSRename: files,
		rpc.ActionFSUpload: files,

		rpc.ActionBackupRun:          backupHost,
		rpc.ActionBackupList:         readOnly,
		rpc.ActionBackupDelete:       backupHost,
		rpc.ActionBackupPush:         backupHost,
		rpc.ActionBackupPull:         backupHost,
		rpc.ActionBackupRemoteList:   readOnly,
		rpc.ActionBackupRemoteDelete: backupHost,
		rpc.ActionBackupTargetTest:   readOnly,

		rpc.ActionSecurityFail2ban: readOnly,
		rpc.ActionFail2banChange:   hostWide,
		rpc.ActionSecurityFirewall: readOnly,

		rpc.ActionToolsRun:    job,
		rpc.ActionToolsStatus: readOnly,
		rpc.ActionToolsList:   readOnly,
	}

	s, _ := newTestServer(t)
	for action := range s.actions {
		reason, ok := decisions[action]
		if !ok {
			t.Errorf("action %q has no site lock decision; add it here and to domainLocked if it changes one site", action)
			continue
		}
		if got, want := domainLocked[action], reason == locked; got != want {
			t.Errorf("%s: domainLocked = %v, but the decision is %q", action, got, reason)
		}
	}
	for action := range decisions {
		if s.actions[action] == nil {
			t.Errorf("decision for unknown action %q", action)
		}
	}
	for action := range domainLocked {
		if s.actions[action] == nil {
			t.Errorf("domainLocked names unknown action %q", action)
		}
	}
}

func TestLockWaitFollowsTheWaitTable(t *testing.T) {
	s, _ := newTestServer(t) // default Timeout: 60s
	within := func(kind lockKind, d time.Duration) time.Duration {
		ctx, cancel := context.WithTimeout(context.Background(), d)
		defer cancel()
		return s.lockWait(ctx, kind)
	}

	// Site: min(deadline, cfg.Timeout) - 5s.
	if got := s.lockWait(context.Background(), siteLock); got != 55*time.Second {
		t.Fatalf("site, no deadline: %v, want 55s", got)
	}
	if got := within(siteLock, time.Minute); got <= 54*time.Second || got > 55*time.Second {
		t.Fatalf("site, 60s deadline: %v, want just under 55s", got)
	}
	if got := within(siteLock, 10*time.Second); got <= 4*time.Second || got > 5*time.Second {
		t.Fatalf("site, 10s deadline: %v, want just under 5s", got)
	}
	if got := within(siteLock, 2*time.Second); got != 0 {
		t.Fatalf("site, 2s deadline: %v, want 0", got)
	}
	// cert.issue/renew and backup.restore get long deadlines for their work;
	// the site wait stays within the default budget.
	for _, action := range []string{rpc.ActionCertIssue, rpc.ActionBackupRestore} {
		if got := within(siteLock, s.timeout(action)); got != 55*time.Second {
			t.Fatalf("site, %s deadline %v: %v, want 55s", action, s.timeout(action), got)
		}
	}

	// Config and site DB: min(20s, deadline - 5s).
	for _, kind := range []lockKind{configLock, siteDBLock} {
		if got := s.lockWait(context.Background(), kind); got != 20*time.Second {
			t.Fatalf("kind %d, no deadline: %v, want 20s", kind, got)
		}
		if got := within(kind, time.Minute); got != 20*time.Second {
			t.Fatalf("kind %d, 60s deadline: %v, want 20s", kind, got)
		}
		if got := within(kind, 10*time.Second); got <= 4*time.Second || got > 5*time.Second {
			t.Fatalf("kind %d, 10s deadline: %v, want just under 5s", kind, got)
		}
		if got := within(kind, 2*time.Second); got != 0 {
			t.Fatalf("kind %d, 2s deadline: %v, want 0", kind, got)
		}
	}
}

func TestLockAnswersBusyNamingTheHolder(t *testing.T) {
	s, _ := newTestServer(t)
	creds := filepath.Join(t.TempDir(), "creds")
	const holder = "meow site add a.com"
	holdSite(t, s.cfg.Root, "a.com", holder)
	holdConfig(t, s.cfg.Root, holder)
	if _, release, err := db.LockSiteCredentials(hostlock.WithOp(context.Background(), holder), creds); err != nil {
		t.Fatal(err)
	} else {
		t.Cleanup(release)
	}

	for _, c := range []struct {
		kind   lockKind
		target string
		prefix string
	}{
		{siteLock, "a.com", "site a.com is being changed by "},
		// The holder is this test process, so hostlock says "held by this process".
		{configLock, "", "the nginx/PHP configuration is "},
		{siteDBLock, creds, "site database provisioning is "},
	} {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second) // no time to wait
		_, _, he := s.lock(ctx, c.kind, c.target)
		cancel()
		if he == nil || he.Code != rpc.CodeBusy {
			t.Fatalf("kind %d: %v, want busy", c.kind, he)
		}
		if !strings.HasPrefix(he.Message, c.prefix) || !strings.Contains(he.Message, `"`+holder+`"`) {
			t.Fatalf("kind %d: busy message %q, want prefix %q naming %q", c.kind, he.Message, c.prefix, holder)
		}
	}
}

func TestLockAnswersTimeoutWhenTheRequestIsDone(t *testing.T) {
	s, _ := newTestServer(t)
	creds := filepath.Join(t.TempDir(), "creds")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for _, c := range []struct {
		kind   lockKind
		target string
		prefix string
	}{
		{siteLock, "a.com", "site lock: "},
		{configLock, "", "configuration lock: "},
		{siteDBLock, creds, "site database lock: "},
	} {
		_, _, he := s.lock(ctx, c.kind, c.target)
		if he == nil || he.Code != rpc.CodeTimeout || !strings.HasPrefix(he.Message, c.prefix) {
			t.Fatalf("kind %d: %v, want timeout with prefix %q", c.kind, he, c.prefix)
		}
	}
}

func TestLockReturnsTheLockedCtxAndRelease(t *testing.T) {
	s, _ := newTestServer(t)
	ctx := hostlock.WithOp(context.Background(), "panel: test a.com")
	lockCtx, release, he := s.lock(ctx, siteLock, "a.com")
	if he != nil {
		t.Fatal(he)
	}
	if h := siteHolder(t, s.cfg.Root, "a.com"); h != "panel: test a.com" {
		t.Fatalf("site lock held by %q", h)
	}
	// The ctx carries the lock, so code below re-enters it.
	if _, again, he := s.lock(lockCtx, siteLock, "a.com"); he != nil {
		t.Fatalf("re-entry: %v", he)
	} else {
		again()
	}
	release()
	if h := siteHolder(t, s.cfg.Root, "a.com"); h != "" {
		t.Fatalf("site lock still held by %q after release", h)
	}
}
