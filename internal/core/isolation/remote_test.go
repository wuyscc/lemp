package isolation

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"meow/internal/core/sys"
)

type recordingRunner struct {
	cmds []sys.Cmd
	res  sys.Result
	err  error
}

func (r *recordingRunner) Run(_ context.Context, c sys.Cmd) (sys.Result, error) {
	r.cmds = append(r.cmds, c)
	return r.res, r.err
}

func TestRemoteProvision(t *testing.T) {
	wantEntry := Entry{
		Domain: "a.example.com",
		ID:     "1234abcd",
		User:   "s_a_example_com",
		UID:    990,
		GID:    990,
		State:  StateProvisioning,
	}
	payload, err := json.Marshal(wantEntry)
	if err != nil {
		t.Fatal(err)
	}

	r := &recordingRunner{res: sys.Result{Stdout: append(payload, '\n')}}
	rem := Remote{Runner: r, Root: "/srv/test"}

	gotEntry, gotPaths, err := rem.Provision(context.Background(), "a.example.com", "")
	if err != nil {
		t.Fatalf("Provision: %v", err)
	}
	if len(r.cmds) != 1 {
		t.Fatalf("ran %d commands, want 1", len(r.cmds))
	}
	wantCmd := "systemd-run --wait --pipe --collect --quiet /usr/local/bin/meow isolation account add a.example.com"
	if got := r.cmds[0].String(); got != wantCmd {
		t.Errorf("cmd = %q, want %q", got, wantCmd)
	}
	if gotEntry != wantEntry {
		t.Errorf("entry = %+v, want %+v", gotEntry, wantEntry)
	}
	wantPaths, err := PathsFor("/srv/test", "a.example.com")
	if err != nil {
		t.Fatal(err)
	}
	if gotPaths != wantPaths {
		t.Errorf("paths = %+v, want %+v", gotPaths, wantPaths)
	}
}

func TestRemoteProvisionWithUser(t *testing.T) {
	payload, _ := json.Marshal(Entry{Domain: "a.example.com", User: "shop"})
	r := &recordingRunner{res: sys.Result{Stdout: payload}}
	rem := Remote{Runner: r, Meow: "/usr/local/bin/meow"}

	if _, _, err := rem.Provision(context.Background(), "a.example.com", "shop"); err != nil {
		t.Fatalf("Provision: %v", err)
	}
	wantTail := []string{"a.example.com", "--user", "shop"}
	args := r.cmds[0].Args
	if len(args) < len(wantTail) || !slices.Equal(args[len(args)-len(wantTail):], wantTail) {
		t.Errorf("args = %v, want tail %v", args, wantTail)
	}
}

func TestRemoteProvisionResumesAccountWithCreationKey(t *testing.T) {
	const domain = "a.example.com"
	key := rand.Text()
	entry := Entry{Domain: domain, CreationKey: key, User: "shop", State: StateActive}
	payload, err := json.Marshal(entry)
	if err != nil {
		t.Fatal(err)
	}
	r := &recordingRunner{res: sys.Result{Stdout: payload}}
	remote := Remote{Runner: r}
	got, _, err := remote.ProvisionForCreation(context.Background(), domain, "shop", key)
	if err != nil || got != entry {
		t.Fatalf("resume: %+v, %v", got, err)
	}
	args := r.cmds[0].Args
	wantTail := []string{domain, "--user", "shop", "--creation-key", key}
	if len(args) < len(wantTail) || !slices.Equal(args[len(args)-len(wantTail):], wantTail) {
		t.Errorf("args = %v, want tail %v", args, wantTail)
	}
	if _, _, err := remote.ProvisionForCreation(context.Background(), domain, "shop", rand.Text()); err == nil {
		t.Fatal("accepted an account entry for a different creation")
	}
}

func TestRemoteProvisionRejectsBadDomain(t *testing.T) {
	r := &recordingRunner{}
	rem := Remote{Runner: r}
	if _, _, err := rem.Provision(context.Background(), "../x", ""); err == nil {
		t.Fatal("expected error for invalid domain")
	}
	if len(r.cmds) != 0 {
		t.Errorf("expected no commands run, got %d", len(r.cmds))
	}
}

func TestRemoteNonZeroExitIncludesStderr(t *testing.T) {
	r := &recordingRunner{
		res: sys.Result{Stderr: []byte("user shop is already taken\n")},
		err: errors.New("exit status 1"),
	}
	rem := Remote{Runner: r}
	_, _, err := rem.Provision(context.Background(), "a.example.com", "shop")
	if err == nil {
		t.Fatal("expected error")
	}
	if !strings.Contains(err.Error(), "user shop is already taken") {
		t.Errorf("err = %q, want stderr included", err.Error())
	}
}

func TestRemoteRemove(t *testing.T) {
	r := &recordingRunner{}
	rem := Remote{Runner: r}
	if err := rem.Remove(context.Background(), "a.example.com"); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	wantCmd := "systemd-run --wait --pipe --collect --quiet /usr/local/bin/meow isolation account remove a.example.com"
	if got := r.cmds[0].String(); got != wantCmd {
		t.Errorf("cmd = %q, want %q", got, wantCmd)
	}

	r2 := &recordingRunner{}
	rem2 := Remote{Runner: r2}
	if err := rem2.Remove(context.Background(), "../x"); err == nil {
		t.Fatal("expected error for invalid domain")
	}
	if len(r2.cmds) != 0 {
		t.Errorf("expected no commands run, got %d", len(r2.cmds))
	}
}

func TestRemotePMA(t *testing.T) {
	r := &recordingRunner{}
	rem := Remote{Runner: r}
	if err := rem.AddPMA(context.Background()); err != nil {
		t.Fatalf("AddPMA: %v", err)
	}
	if err := rem.RemovePMA(context.Background()); err != nil {
		t.Fatalf("RemovePMA: %v", err)
	}
	if len(r.cmds) != 2 {
		t.Fatalf("ran %d commands, want 2", len(r.cmds))
	}
	if got, want := r.cmds[0].String(), "systemd-run --wait --pipe --collect --quiet /usr/local/bin/meow isolation account pma add"; got != want {
		t.Errorf("cmd[0] = %q, want %q", got, want)
	}
	if got, want := r.cmds[1].String(), "systemd-run --wait --pipe --collect --quiet /usr/local/bin/meow isolation account pma remove"; got != want {
		t.Errorf("cmd[1] = %q, want %q", got, want)
	}
}

func TestRemoteProvisionPreservesTypedSentinels(t *testing.T) {
	tests := []struct {
		name     string
		code     int
		stderr   string
		want     error
		wantNone bool
	}{
		{
			name:   "site files exist",
			code:   ExitSiteFilesExist,
			stderr: "meow: /var/www/a.example.com/public_html is not empty\n",
			want:   ErrSiteFilesExist,
		},
		{
			name:   "user taken",
			code:   ExitUserTaken,
			stderr: "meow: user name shop is already taken\n",
			want:   ErrUserTaken,
		},
		{
			name:   "user mismatch",
			code:   ExitUserMismatch,
			stderr: "meow: site account was already prepared with user other\n",
			want:   ErrUserMismatch,
		},
		{
			name:     "generic failure",
			code:     1,
			stderr:   "meow: boom\n",
			wantNone: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := &recordingRunner{
				res: sys.Result{ExitCode: tc.code, Stderr: []byte(tc.stderr)},
				err: &sys.ExitError{Cmd: sys.Cmd{Name: "systemd-run"}, Code: tc.code},
			}
			rem := Remote{Runner: r}
			_, _, err := rem.ProvisionForCreation(context.Background(), "a.example.com", "shop", "")
			if err == nil {
				t.Fatal("expected error")
			}
			if !strings.Contains(err.Error(), strings.TrimSpace(tc.stderr)) {
				t.Errorf("err = %q, want stderr included", err.Error())
			}
			sentinels := []error{ErrSiteFilesExist, ErrUserTaken, ErrUserMismatch}
			for _, s := range sentinels {
				got := errors.Is(err, s)
				want := !tc.wantNone && s == tc.want
				if got != want {
					t.Errorf("errors.Is(err, %v) = %v, want %v", s, got, want)
				}
			}
		})
	}
}
