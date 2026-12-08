package isolation

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"meow/internal/core/sys"
)

// fakeProc writes /proc/<pid>/status under the test root.
func fakeProc(t *testing.T, root string, pid, uid int, state string) string {
	t.Helper()
	dir := filepath.Join(root, "proc", fmt.Sprint(pid))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	status := fmt.Sprintf("Name:\tx\nState:\t%s\nUid:\t%d\t%d\t%d\t%d\nThreads:\t1\n", state, uid, uid, uid, uid)
	if err := os.WriteFile(filepath.Join(dir, "status"), []byte(status), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func killCalls(calls []sys.Cmd) []sys.Cmd {
	return slices.DeleteFunc(calls, func(c sys.Cmd) bool { return c.Name != "sh" })
}

func TestKillProcesses(t *testing.T) {
	h := newFakeHost(t)
	e, _ := h.provision(t)
	proc := fakeProc(t, h.root, 100, e.UID, "S (sleeping)")
	fakeProc(t, h.root, 101, e.UID, "Z (zombie)")
	fakeProc(t, h.root, 102, 0, "S (sleeping)")
	kills := 0
	pr := h.provisioner()
	pr.Runner = sys.RunnerFunc(func(ctx context.Context, c sys.Cmd) (sys.Result, error) {
		res, err := h.Run(ctx, c)
		if c.Name == "sh" {
			if kills++; kills == 3 { // the process takes a while to go
				_ = os.RemoveAll(proc)
			}
			return res, &sys.ExitError{Cmd: c, Code: 1}
		}
		return res, err
	})
	if err := pr.KillProcesses(context.Background(), testDomain); err != nil {
		t.Fatal(err)
	}
	calls := killCalls(h.Calls())
	if len(calls) != 3 {
		t.Fatalf("kills = %d", len(calls))
	}
	// The command checks for itself that it is not run by anyone else.
	want := []string{"-c", `[ "$(id -u)" = "$1" ] && kill -9 -1`, "sh", "990"}
	if c := calls[0]; c.User != e.User || !slices.Equal(c.Args, want) {
		t.Errorf("kill: user=%q args=%q", c.User, c.Args)
	}
}

func TestKillProcessesReportsSurvivors(t *testing.T) {
	h := newFakeHost(t)
	e, _ := h.provision(t)
	fakeProc(t, h.root, 4242, e.UID, "S (sleeping)")
	err := h.provisioner().KillProcesses(context.Background(), testDomain)
	if err == nil || !strings.Contains(err.Error(), "4242") {
		t.Fatalf("err = %v", err)
	}
	if n := len(killCalls(h.Calls())); n != killAttempts {
		t.Errorf("kills = %d, want %d", n, killAttempts)
	}
}

func TestKillProcessesOnlyForAHalfMadeSitesOwnUser(t *testing.T) {
	for name, spoil := range map[string]func(h *fakeHost, e Entry){
		"active site": func(h *fakeHost, e Entry) {
			if err := h.provisioner().Activate(e.Domain); err != nil {
				panic(err)
			}
		},
		"uid 0": func(h *fakeHost, e Entry) {
			e.UID = 0
			h.accounts[e.User] = 0
			if err := RegistryAt(h.root).Put(e); err != nil {
				panic(err)
			}
		},
		"another account of the name": func(h *fakeHost, e Entry) { h.accounts[e.User] = 1234 },
		"account gone":                func(h *fakeHost, e Entry) { delete(h.accounts, e.User) },
		"not registered": func(h *fakeHost, e Entry) {
			if err := RegistryAt(h.root).Delete(e.Domain); err != nil {
				panic(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := newFakeHost(t)
			e, _ := h.provision(t)
			spoil(h, e)
			if err := h.provisioner().KillProcesses(context.Background(), testDomain); err != nil {
				t.Fatal(err)
			}
			if calls := killCalls(h.Calls()); len(calls) != 0 {
				t.Errorf("ran %v", calls)
			}
		})
	}
}

// Run as root, for example in a throwaway container.
func TestKillProcessesForReal(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root")
	}
	const name = "nobody"
	uid, gid, err := Provisioner{}.lookup(name)
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	if err := RegistryAt(root).Put(Entry{Domain: testDomain, ID: "0123abcd", User: name, UID: uid, GID: gid, State: StateProvisioning}); err != nil {
		t.Fatal(err)
	}
	// Each leaves the command's process group, as escaping code would.
	for range 3 {
		if _, err := (sys.Exec{}).Run(context.Background(), sys.Cmd{
			Name: "sh", Args: []string{"-c", "setsid sleep 60 >/dev/null 2>&1 & sleep 0.2"}, User: name,
		}); err != nil {
			t.Fatal(err)
		}
	}
	// The scan reads the real /proc.
	real := Provisioner{}
	before, err := waitFor(func() ([]int, error) { return real.processes(uid) }, 3)
	if err != nil || len(before) != 3 {
		t.Fatalf("processes before = %v %v", before, err)
	}
	if err := os.Symlink("/proc", filepath.Join(root, "proc")); err != nil {
		t.Fatal(err)
	}
	if err := (Provisioner{Runner: sys.Exec{}, Root: root}).KillProcesses(context.Background(), testDomain); err != nil {
		t.Fatal(err)
	}
	if after, err := real.processes(uid); err != nil || len(after) != 0 {
		t.Errorf("processes after = %v %v", after, err)
	}
}

func waitFor(list func() ([]int, error), n int) (got []int, err error) {
	for range 200 {
		if got, err = list(); err != nil || len(got) == n {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	return got, err
}
