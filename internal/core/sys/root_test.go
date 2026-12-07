package sys

import (
	"os"
	"path/filepath"
	"testing"
)

func TestNewRootAndString(t *testing.T) {
	cases := []struct {
		name   string
		root   Root
		want   string
		isHost bool
	}{
		{name: "zero-value", root: Root{}, want: "/", isHost: true},
		{name: "empty", root: NewRoot(""), want: "/", isHost: true},
		{name: "slash", root: NewRoot("/"), want: "/", isHost: true},
		{name: "double-slash", root: NewRoot("//"), want: "/", isHost: true},
		{name: "temp-dir", root: NewRoot("/tmp/x"), want: "/tmp/x", isHost: false},
		{name: "temp-dir-trailing-slash", root: NewRoot("/tmp/x/"), want: "/tmp/x", isHost: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.root.String(); got != tc.want {
				t.Fatalf("String() = %q, want %q", got, tc.want)
			}
			if got := tc.root.IsHost(); got != tc.isHost {
				t.Fatalf("IsHost() = %v, want %v", got, tc.isHost)
			}
		})
	}
}

func TestRootPath(t *testing.T) {
	cases := []struct {
		name string
		root Root
		rel  string
		want string
	}{
		{name: "zero-leading-slash", root: Root{}, rel: "/etc/os-release", want: "/etc/os-release"},
		{name: "zero-no-leading-slash", root: Root{}, rel: "etc/os-release", want: "/etc/os-release"},
		{name: "empty-leading-slash", root: NewRoot(""), rel: "/etc/os-release", want: "/etc/os-release"},
		{name: "empty-no-leading-slash", root: NewRoot(""), rel: "etc/os-release", want: "/etc/os-release"},
		{name: "slash-leading-slash", root: NewRoot("/"), rel: "/etc/os-release", want: "/etc/os-release"},
		{name: "slash-no-leading-slash", root: NewRoot("/"), rel: "etc/os-release", want: "/etc/os-release"},
		{name: "temp-leading-slash", root: NewRoot("/tmp/x"), rel: "/etc/os-release", want: "/tmp/x/etc/os-release"},
		{name: "temp-no-leading-slash", root: NewRoot("/tmp/x"), rel: "etc/os-release", want: "/tmp/x/etc/os-release"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.root.Path(tc.rel); got != tc.want {
				t.Fatalf("Path(%q) = %q, want %q", tc.rel, got, tc.want)
			}
		})
	}
}

func TestRootReadFile(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "etc/os-release")
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		t.Fatal(err)
	}
	want := "ID=ubuntu\n"
	if err := os.WriteFile(target, []byte(want), 0o644); err != nil {
		t.Fatal(err)
	}

	r := NewRoot(dir)
	for _, rel := range []string{"etc/os-release", "/etc/os-release"} {
		got, err := r.ReadFile(rel)
		if err != nil {
			t.Fatalf("ReadFile(%q) error = %v", rel, err)
		}
		if string(got) != want {
			t.Fatalf("ReadFile(%q) = %q, want %q", rel, string(got), want)
		}
	}

	if _, err := r.ReadFile("etc/missing"); err == nil {
		t.Fatal("ReadFile(missing) = nil, want error")
	}
}
