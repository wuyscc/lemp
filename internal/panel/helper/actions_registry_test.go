package helper

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"meow/internal/panel/helper/rpc"
)

// TestEveryActionConstantIsDeclared derives the action list from the Action*
// constants in rpc/protocol.go: each has exactly one declaration with a
// handler (a map literal rejects a second one), so a constant without one
// fails here instead of answering "unknown action" at run time, and no
// declaration names an action the panel cannot send.
func TestEveryActionConstantIsDeclared(t *testing.T) {
	files, err := filepath.Glob("rpc/*.go")
	if err != nil || len(files) == 0 {
		t.Fatalf("no rpc sources: %v", err)
	}
	fset := token.NewFileSet()
	consts := map[string]string{} // constant name -> wire name
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		tree, err := parser.ParseFile(fset, f, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		isProtocol := filepath.Base(f) == "protocol.go"
		ast.Inspect(tree, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.ValueSpec:
				if !isProtocol {
					return true
				}
				for i, id := range n.Names {
					if !strings.HasPrefix(id.Name, "Action") || i >= len(n.Values) {
						continue
					}
					if lit, ok := n.Values[i].(*ast.BasicLit); ok && lit.Kind == token.STRING {
						consts[id.Name] = strings.Trim(lit.Value, `"`)
					}
				}
			}
			return true
		})
	}
	if len(consts) == 0 {
		t.Fatal("found no Action constants in rpc/protocol.go")
	}
	s, _ := newTestServer(t)
	wires := map[string]bool{}
	for name, wire := range consts {
		wires[wire] = true
		if s.actions[wire].run == nil {
			t.Errorf("rpc.%s (%q) has no declaration with a handler in Server.declare", name, wire)
		}
	}
	for wire := range s.actions {
		if !wires[wire] {
			t.Errorf("declaration for %q, which is no rpc.Action* constant", wire)
		}
	}
}

// TestActionPolicyTable pins every action whose policy is not the default:
// whether Handle takes its site lock, how it runs against s.mu, and the
// deadline serveConn gives it. The values are written out so that dropping a
// site lock, a mutex policy or a timeout from a declaration fails here. Every
// action missing from the table must have the default policy: no site lock
// in Handle, s.mu held, cfg.Timeout.
func TestActionPolicyTable(t *testing.T) {
	type policy struct {
		siteLock bool
		mutex    mutexPolicy
		timeout  time.Duration
	}
	const (
		def    = time.Minute                   // cfg.Timeout in newTestServer
		acme   = 150*time.Second + time.Minute // cfg.ACMETimeout + cfg.Timeout
		backup = 2 * time.Hour                 // cfg.BackupTimeout
		pkg    = 4 * time.Minute               // repository metadata refresh
		dbRst  = 150 * time.Second             // database restart and rollback restart
	)
	want := map[string]policy{
		// ClamAV has its own lock and must answer status while a job runs.
		rpc.ActionClamAV:          {false, networkOnly, def},
		rpc.ActionSvcObserve:      {false, networkOnly, def},
		rpc.ActionSvcList:         {false, networkOnly, def},
		rpc.ActionClamAVConfigure: {false, networkOnly, def},
		rpc.ActionClamAVInstall:   {false, networkOnly, def},
		rpc.ActionClamAVScan:      {false, networkOnly, def},
		rpc.ActionClamAVUpdate:    {false, networkOnly, def},
		rpc.ActionClamAVJob:       {false, networkOnly, def},
		rpc.ActionClamAVReport:    {false, networkOnly, def},

		// Site-locked: Handle takes the site lifecycle lock, then s.mu.
		rpc.ActionNginxWriteVhost:     {true, holdsMutex, def},
		rpc.ActionNginxDeleteVhost:    {true, holdsMutex, def},
		rpc.ActionNginxSnippetApply:   {true, holdsMutex, def},
		rpc.ActionNginxSnippetRemove:  {true, holdsMutex, def},
		rpc.ActionSiteServing:         {true, holdsMutex, def},
		rpc.ActionPHPWritePool:        {true, holdsMutex, def},
		rpc.ActionPHPDeletePool:       {true, holdsMutex, def},
		rpc.ActionCertIssue:           {true, holdsMutex, acme},
		rpc.ActionCertRenew:           {true, holdsMutex, acme},
		rpc.ActionCertUpload:          {true, holdsMutex, def},
		rpc.ActionCertRemove:          {true, holdsMutex, def},
		rpc.ActionCronWrite:           {true, holdsMutex, def},
		rpc.ActionSiteCreate:          {true, holdsMutex, def},
		rpc.ActionSitePrepareCreation: {true, holdsMutex, 165 * time.Second},
		rpc.ActionSiteRemove:          {true, holdsMutex, def},
		rpc.ActionSiteDatabase:        {true, holdsMutex, def},

		// Restarts the database server under the config lock (ApplyNetwork
		// takes it), like tune's database restart.
		rpc.ActionDBNetworkSet: {false, holdsMutex, dbRst},
		rpc.ActionDBLoggingSet: {false, holdsMutex, dbRst},

		// Long-running backups: no s.mu, the backup budget.
		rpc.ActionBackupRun:     {false, longRunning, backup},
		rpc.ActionBackupRestore: {false, longRunning, backup},
		rpc.ActionBackupPush:    {false, longRunning, backup},
		rpc.ActionBackupPull:    {false, longRunning, backup},

		// Network-only: no s.mu.
		rpc.ActionPackageStatus:      {false, networkOnly, def},
		rpc.ActionPackageCheck:       {false, networkOnly, pkg},
		rpc.ActionPackageSystem:      {false, networkOnly, def},
		rpc.ActionPackageSystemCheck: {false, networkOnly, pkg},
		rpc.ActionPHPPackages:        {false, networkOnly, def},
		rpc.ActionPHPLegacy:          {false, networkOnly, def},
		rpc.ActionBackupRemoteList:   {false, networkOnly, def},
		rpc.ActionBackupRemoteDelete: {false, networkOnly, def},
		rpc.ActionBackupTargetTest:   {false, networkOnly, def},
		rpc.ActionCertGet:            {false, networkOnly, def},
		rpc.ActionSiteWWW:            {false, networkOnly, def},
		rpc.ActionSiteLinkedDatabase: {false, networkOnly, def},
		rpc.ActionToolsRun:           {false, networkOnly, def},
		rpc.ActionToolsStatus:        {false, networkOnly, def},
		rpc.ActionToolsList:          {false, networkOnly, def},

		rpc.ActionSystemSelfUpdateStatus: {false, networkOnly, def},
	}
	s, _ := newTestServer(t) // Timeout 60s, ACMETimeout 150s, BackupTimeout 2h
	for action := range want {
		if _, ok := s.actions[action]; !ok {
			t.Errorf("table lists %q, which has no declaration", action)
		}
	}
	for action, d := range s.actions {
		w, listed := want[action]
		if !listed {
			w = policy{false, holdsMutex, def}
		}
		got := policy{d.site == takesSiteLock, d.mutex, s.timeout(action)}
		if got != w {
			what := "the table"
			if !listed {
				what = "the default (not in the table)"
			}
			t.Errorf("%s: policy %+v, want %s %+v", action, got, what, w)
		}
	}
}
