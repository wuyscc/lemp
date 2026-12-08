package sys

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestExecUnknownUserDoesNotRun(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "ran")
	_, err := (Exec{}).Run(context.Background(), Cmd{Name: "touch", Args: []string{marker}, User: "meow-no-such-user"})
	var unknown user.UnknownUserError
	if !errors.As(err, &unknown) {
		t.Fatalf("err = %v, want an unknown user", err)
	}
	if _, err := os.Stat(marker); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the command ran: %v", err)
	}
}

func TestAsAccount(t *testing.T) {
	account := &user.User{Username: "s_a", Uid: "990", Gid: "991", HomeDir: "/meow/a"}
	t.Setenv("MEOW_SECRET", "x")

	cmd := exec.Command("true")
	if err := asAccount(cmd, Cmd{Name: "true", User: "s_a"}, account); err != nil {
		t.Fatal(err)
	}
	cred := cmd.SysProcAttr.Credential
	if cred.Uid != 990 || cred.Gid != 991 || !slices.Equal(cred.Groups, []uint32{991}) || cred.NoSetGroups {
		t.Errorf("credential = %+v", cred)
	}
	// Without its own session the process could type into root's terminal.
	if !cmd.SysProcAttr.Setsid {
		t.Error("no new session")
	}
	want := []string{"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin", "HOME=/meow/a", "USER=s_a"}
	if !slices.Equal(cmd.Env, want) {
		t.Errorf("env = %q, want %q", cmd.Env, want)
	}
	if cmd.Dir != "/" {
		t.Errorf("dir = %q", cmd.Dir)
	}

	cmd = exec.Command("true")
	cmd.Dir, cmd.Env = "/srv", []string{"A=1"}
	if err := asAccount(cmd, Cmd{Name: "true", User: "s_a", Dir: "/srv", Env: []string{"A=1"}}, account); err != nil {
		t.Fatal(err)
	}
	if cmd.Dir != "/srv" || !slices.Equal(cmd.Env, []string{"A=1"}) {
		t.Errorf("dir = %q env = %q", cmd.Dir, cmd.Env)
	}
}

func TestRunDetachedKillsWhatTheCommandLeaves(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "survived")
	cmd := exec.CommandContext(context.Background(), "sh", "-c", `(sleep 1; touch "$0") >/dev/null 2>&1 &`, marker)
	if err := runDetached(cmd); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Second)
	if _, err := os.Stat(marker); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the background process survived: %v", err)
	}
}

// Ctrl-C does not reach a process in another session by itself.
func TestRunDetachedPassesOnInterrupt(t *testing.T) {
	cmd := exec.CommandContext(context.Background(), "sh", "-c", `kill -INT "$PPID"; sleep 30`)
	start := time.Now()
	err := runDetached(cmd)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want canceled", err)
	}
	if time.Since(start) > 10*time.Second {
		t.Fatal("the command was not stopped")
	}
}

// Run as root, for example in a throwaway container.
func TestExecAsUser(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root")
	}
	t.Setenv("MEOW_SECRET", "x")
	res, err := (Exec{}).Run(context.Background(), Cmd{Name: "sh", Args: []string{"-c", "id -u; id -G; pwd; env"}, User: "nobody"})
	if err != nil {
		t.Fatal(err, string(res.Stderr))
	}
	account, err := user.Lookup("nobody")
	if err != nil {
		t.Fatal(err)
	}
	out := string(res.Stdout)
	if want := account.Uid + "\n" + account.Gid + "\n/\n"; !strings.HasPrefix(out, want) {
		t.Errorf("output %q, want prefix %q", out, want)
	}
	if strings.Contains(out, "MEOW_SECRET") || !strings.Contains(out, "USER=nobody\n") {
		t.Errorf("environment: %q", out)
	}
}
