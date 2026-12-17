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
		siteLock    bool
		mutex       mutexPolicy
		timeout     time.Duration
		compactDiag bool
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
		rpc.ActionClamAV:          {false, networkOnly, def, false},
		rpc.ActionSvcList:         {false, networkOnly, def, false},
		rpc.ActionClamAVConfigure: {false, networkOnly, def, true},
		rpc.ActionClamAVInstall:   {false, networkOnly, def, true},
		rpc.ActionClamAVScan:      {false, networkOnly, def, true},
		rpc.ActionClamAVUpdate:    {false, networkOnly, def, true},
		rpc.ActionClamAVJob:       {false, networkOnly, def, false},
		rpc.ActionClamAVReport:    {false, networkOnly, def, false},

		// Host-security mutations log CompactDiagnostic details on exec/IO failures.
		rpc.ActionSecuritySSHStage:   {false, holdsMutex, def, true},
		rpc.ActionSecurityNFTStage:   {false, holdsMutex, def, true},
		rpc.ActionSecurityFinish:     {false, holdsMutex, def, true},
		rpc.ActionSecurityProbesSet:  {false, holdsMutex, def, true},
		rpc.ActionProbeMonitorSet:    {false, holdsMutex, def, true},
		rpc.ActionProbeMonitorAction: {false, holdsMutex, def, true},

		// Site-locked: Handle takes the site lifecycle lock, then s.mu.
		rpc.ActionNginxWriteVhost:    {true, holdsMutex, def, false},
		rpc.ActionNginxSnippetApply:  {true, holdsMutex, def, false},
		rpc.ActionNginxSnippetRemove: {true, holdsMutex, def, false},
		rpc.ActionSiteServing:        {true, holdsMutex, def, false},
		rpc.ActionCertIssue:          {true, holdsMutex, acme, false},
		rpc.ActionCertRenew:          {true, holdsMutex, acme, false},
		rpc.ActionCertUpload:         {true, holdsMutex, def, false},
		rpc.ActionCertRemove:         {true, holdsMutex, def, false},
		rpc.ActionCronWrite:          {true, holdsMutex, def, false},
		rpc.ActionSiteCreate:         {true, holdsMutex, def, false},
		rpc.ActionSitePrepareCreation: {true, holdsMutex, 165 * time.Second, false},
		rpc.ActionSiteRemove:         {true, holdsMutex, def, false},
		rpc.ActionSiteDatabase:       {true, holdsMutex, def, false},

		// Restarts the database server under the config lock (ApplyNetwork
		// takes it), like tune's database restart.
		rpc.ActionDBNetworkSet: {false, holdsMutex, dbRst, false},
		rpc.ActionDBLoggingSet: {false, holdsMutex, dbRst, false},

		// Long-running backups: no s.mu, the backup budget.
		rpc.ActionBackupRun:     {false, longRunning, backup, false},
		rpc.ActionBackupRestore: {false, longRunning, backup, false},
		rpc.ActionBackupPush:    {false, longRunning, backup, false},
		rpc.ActionBackupPull:    {false, longRunning, backup, false},

		// Network-only: no s.mu.
		rpc.ActionPackageStatus:      {false, networkOnly, def, false},
		rpc.ActionPackageCheck:       {false, networkOnly, pkg, false},
		rpc.ActionPackageSystem:      {false, networkOnly, def, false},
		rpc.ActionPackageSystemCheck: {false, networkOnly, pkg, false},
		rpc.ActionPHPPackages:        {false, networkOnly, def, false},
		rpc.ActionPHPLegacy:          {false, networkOnly, def, false},
		rpc.ActionBackupRemoteList:   {false, networkOnly, def, false},
		rpc.ActionBackupRemoteDelete: {false, networkOnly, def, false},
		rpc.ActionBackupTargetTest:   {false, networkOnly, def, false},
		rpc.ActionCertGet:            {false, networkOnly, def, false},
		rpc.ActionSiteWWW:            {false, networkOnly, def, false},
		rpc.ActionSiteLinkedDatabase: {false, networkOnly, def, false},
		rpc.ActionToolsRun:           {false, networkOnly, def, false},
		rpc.ActionToolsStatus:        {false, networkOnly, def, false},
		rpc.ActionToolsList:          {false, networkOnly, def, false},

		rpc.ActionSystemSelfUpdateStatus: {false, networkOnly, def, false},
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
			w = policy{false, holdsMutex, def, false}
		}
		got := policy{d.site == takesSiteLock, d.mutex, s.timeout(action), d.compactDiag}
		if got != w {
			what := "the table"
			if !listed {
				what = "the default (not in the table)"
			}
			t.Errorf("%s: policy %+v, want %s %+v", action, got, what, w)
		}
	}
}
