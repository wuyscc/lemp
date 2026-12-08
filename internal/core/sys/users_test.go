package sys

import (
	"context"
	"errors"
	"os"
	"os/user"
	"path/filepath"
	"reflect"
	"testing"
)

func TestEnsureSystemUser(t *testing.T) {
	ctx := context.Background()

	t.Run("creates missing user without home", func(t *testing.T) {
		f := NewFake()
		f.On("id site_example_com", Result{ExitCode: 1}, errors.New("no such user"))
		if err := EnsureSystemUser(ctx, f, "site_example_com", ""); err != nil {
			t.Fatalf("EnsureSystemUser: %v", err)
		}
		want := []string{
			"id site_example_com",
			"useradd --system --user-group --no-create-home --shell /usr/sbin/nologin site_example_com",
		}
		if got := f.Lines(); !reflect.DeepEqual(got, want) {
			t.Fatalf("calls = %v, want %v", got, want)
		}
	})

	t.Run("creates missing user with home", func(t *testing.T) {
		f := NewFake()
		f.On("id lemp", Result{ExitCode: 1}, errors.New("no such user"))
		if err := EnsureSystemUser(ctx, f, "lemp", "/var/lib/meow-panel"); err != nil {
			t.Fatalf("EnsureSystemUser: %v", err)
		}
		want := []string{
			"id lemp",
			"useradd --system --user-group --home-dir /var/lib/meow-panel --no-create-home --shell /usr/sbin/nologin lemp",
		}
		if got := f.Lines(); !reflect.DeepEqual(got, want) {
			t.Fatalf("calls = %v, want %v", got, want)
		}
	})

	t.Run("skips useradd when user exists", func(t *testing.T) {
		f := NewFake()
		if err := EnsureSystemUser(ctx, f, "lemp", "/var/lib/meow-panel"); err != nil {
			t.Fatalf("EnsureSystemUser: %v", err)
		}
		want := []string{"id lemp"}
		if got := f.Lines(); !reflect.DeepEqual(got, want) {
			t.Fatalf("calls = %v, want %v", got, want)
		}
	})

	t.Run("propagates useradd error", func(t *testing.T) {
		f := NewFake()
		f.On("id lemp", Result{ExitCode: 1}, errors.New("no such user"))
		f.On("useradd --system --user-group --no-create-home --shell /usr/sbin/nologin lemp", Result{ExitCode: 1}, errors.New("useradd failed"))
		if err := EnsureSystemUser(ctx, f, "lemp", ""); err == nil {
			t.Fatal("expected error, got nil")
		}
	})

	t.Run("validates runner and name", func(t *testing.T) {
		if err := EnsureSystemUser(ctx, nil, "lemp", ""); err == nil {
			t.Fatal("expected nil runner error")
		}
		if err := EnsureSystemUser(ctx, NewFake(), "", ""); err == nil {
			t.Fatal("expected empty name error")
		}
	})
}

func TestRemoveSystemUser(t *testing.T) {
	ctx := context.Background()

	t.Run("removes existing user", func(t *testing.T) {
		f := NewFake()
		if err := RemoveSystemUser(ctx, f, "site_example_com"); err != nil {
			t.Fatalf("RemoveSystemUser: %v", err)
		}
		want := []string{
			"id site_example_com",
			"userdel site_example_com",
		}
		if got := f.Lines(); !reflect.DeepEqual(got, want) {
			t.Fatalf("calls = %v, want %v", got, want)
		}
	})

	t.Run("noop when user missing", func(t *testing.T) {
		f := NewFake()
		f.On("id site_example_com", Result{ExitCode: 1}, &ExitError{Code: 1})
		if err := RemoveSystemUser(ctx, f, "site_example_com"); err != nil {
			t.Fatalf("RemoveSystemUser: %v", err)
		}
		want := []string{"id site_example_com"}
		if got := f.Lines(); !reflect.DeepEqual(got, want) {
			t.Fatalf("calls = %v, want %v", got, want)
		}
	})

	t.Run("reports an id that could not run", func(t *testing.T) {
		f := NewFake()
		boom := errors.New("id did not start")
		f.On("id lemp", Result{}, boom)
		if err := RemoveSystemUser(ctx, f, "lemp"); !errors.Is(err, boom) {
			t.Fatalf("err = %v, want %v", err, boom)
		}
		if got := f.Lines(); !reflect.DeepEqual(got, []string{"id lemp"}) {
			t.Fatalf("calls = %v", got)
		}
	})

	t.Run("validates runner and name", func(t *testing.T) {
		if err := RemoveSystemUser(ctx, nil, "lemp"); err == nil {
			t.Fatal("expected nil runner error")
		}
		if err := RemoveSystemUser(ctx, NewFake(), ""); err == nil {
			t.Fatal("expected empty name error")
		}
	})
}

func TestChownAndChownR(t *testing.T) {
	ctx := context.Background()
	f := NewFake()

	if err := Chown(ctx, f, "/tmp/bin", "root", "root"); err != nil {
		t.Fatalf("Chown: %v", err)
	}
	if err := ChownR(ctx, f, "/var/www/site", "root", "nginx"); err != nil {
		t.Fatalf("ChownR: %v", err)
	}
	if err := Chown(ctx, f, "/tmp/only-owner", "lemp", ""); err != nil {
		t.Fatalf("Chown owner only: %v", err)
	}
	if err := ChownGroup(ctx, f, "/etc/nginx/htpasswd", "nginx"); err != nil {
		t.Fatalf("ChownGroup with runner: %v", err)
	}

	want := []string{
		"chown root:root /tmp/bin",
		"chown -R root:nginx /var/www/site",
		"chown lemp /tmp/only-owner",
		"chown :nginx /etc/nginx/htpasswd",
	}
	if got := f.Lines(); !reflect.DeepEqual(got, want) {
		t.Fatalf("calls = %v, want %v", got, want)
	}

	if err := Chown(ctx, f, "/tmp/x", "", ""); err == nil {
		t.Fatal("expected error for empty owner and group")
	}
	if err := ChownGroup(ctx, f, "/tmp/x", ""); err == nil {
		t.Fatal("expected error for empty group")
	}
}

func TestChownGroupNilRunner(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	p := filepath.Join(dir, "htpasswd")
	if err := os.WriteFile(p, []byte("u:h\n"), 0o640); err != nil {
		t.Fatal(err)
	}

	cur, err := user.Current()
	if err != nil {
		t.Skipf("user.Current: %v", err)
	}
	if err := ChownGroup(ctx, nil, p, cur.Username); err != nil {
		t.Fatalf("ChownGroup(%q): %v", cur.Username, err)
	}
	if err := ChownGroup(ctx, nil, p, "nonexistent-group-xyz-99999"); err == nil {
		t.Fatal("expected error for nonexistent group")
	}
}

func TestSetWebTreePerms(t *testing.T) {
	ctx := context.Background()

	t.Run("full tree", func(t *testing.T) {
		f := NewFake()
		if err := SetWebTreePerms(ctx, f, "/var/www/app", "root", "nginx", "750", "640"); err != nil {
			t.Fatalf("SetWebTreePerms: %v", err)
		}
		want := []string{
			"chown -R root:nginx /var/www/app",
			"find /var/www/app -type d -exec chmod 750 {} +",
			"find /var/www/app -type f -exec chmod 640 {} +",
		}
		if got := f.Lines(); !reflect.DeepEqual(got, want) {
			t.Fatalf("calls = %v, want %v", got, want)
		}
	})

	t.Run("skips empty steps", func(t *testing.T) {
		f := NewFake()
		if err := SetWebTreePerms(ctx, f, "/var/www/app", "", "", "750", ""); err != nil {
			t.Fatalf("SetWebTreePerms: %v", err)
		}
		want := []string{
			"find /var/www/app -type d -exec chmod 750 {} +",
		}
		if got := f.Lines(); !reflect.DeepEqual(got, want) {
			t.Fatalf("calls = %v, want %v", got, want)
		}
	})

	t.Run("stops on error", func(t *testing.T) {
		f := NewFake()
		f.On("chown -R root:nginx /var/www/app", Result{ExitCode: 1}, errors.New("boom"))
		if err := SetWebTreePerms(ctx, f, "/var/www/app", "root", "nginx", "750", "640"); err == nil {
			t.Fatal("expected error")
		}
		if got := len(f.Lines()); got != 1 {
			t.Fatalf("expected 1 call before error, got %d", got)
		}
	})
}
