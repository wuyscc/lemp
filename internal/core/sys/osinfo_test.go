package sys

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParse(t *testing.T) {
	cases := []struct {
		name, in string
		want     OSInfo
		err      string
	}{
		{"ubuntu22", "ID=ubuntu\nVERSION_ID=\"22.04\"\nVERSION_CODENAME=jammy\n", OSInfo{ID: "ubuntu", Version: "22.04", Codename: "jammy", Family: "debian", Major: 22}, ""},
		{"ubuntu24", "ID=ubuntu\nVERSION_ID=\"24.04\"\nVERSION_CODENAME=noble\n", OSInfo{ID: "ubuntu", Version: "24.04", Codename: "noble", Family: "debian", Major: 24}, ""},
		{"debian11", "ID=debian\nVERSION_ID=\"11\"\nVERSION_CODENAME=bullseye\n", OSInfo{ID: "debian", Version: "11", Codename: "bullseye", Family: "debian", Major: 11}, ""},
		{"debian12", "ID=debian\nVERSION_ID=\"12\"\n", OSInfo{ID: "debian", Version: "12", Family: "debian", Major: 12}, ""},
		{"debian10", "ID=debian\nVERSION_ID=\"10\"\n", OSInfo{}, "Debian 11+ required."},
		{"ubuntu20", "ID=ubuntu\nVERSION_ID=\"20.04\"\n", OSInfo{}, "Ubuntu 22.04+ required."},
		{"rocky9", "ID=\"rocky\"\nVERSION_ID=\"9.3\"\n", OSInfo{ID: "rocky", Version: "9.3", Family: "rhel", Major: 9}, ""},
		{"alma8", "ID=\"almalinux\"\nVERSION_ID=\"8.9\"\n", OSInfo{ID: "almalinux", Version: "8.9", Family: "rhel", Major: 8}, ""},
		{"rhel9", "ID=\"rhel\"\nVERSION_ID=\"9.2\"\n", OSInfo{ID: "rhel", Version: "9.2", Family: "rhel", Major: 9}, ""},
		{"centos8", "ID=\"centos\"\nVERSION_ID=\"8\"\n", OSInfo{ID: "centos", Version: "8", Family: "rhel", Major: 8}, ""},
		{"ubuntu2110", "ID=ubuntu\nVERSION_ID=\"21.10\"\n", OSInfo{}, "Ubuntu 22.04+ required."},
		{"el7", "ID=\"centos\"\nVERSION_ID=\"7\"\n", OSInfo{}, "EL 8+ required."},
		{"fedora", "ID=fedora\nVERSION_ID=40\n", OSInfo{}, "Unsupported OS: fedora 40 (supported: Ubuntu, Debian, Rocky, AlmaLinux)."},
		{"noversion", "ID=ubuntu\n", OSInfo{}, "Ubuntu 22.04+ required."},
		{"noid", "VERSION_ID=1\n", OSInfo{}, "Unsupported OS: unknown 1 (supported: Ubuntu, Debian, Rocky, AlmaLinux)."},
		{"comments", "# c\n\nID=debian\nVERSION_ID=\"12\"\n", OSInfo{ID: "debian", Version: "12", Family: "debian", Major: 12}, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := ParseOSRelease(c.in)
			if c.err != "" {
				if err == nil || err.Error() != c.err {
					t.Fatalf("err %v want %q", err, c.err)
				}
				return
			}
			if err != nil || got != c.want {
				t.Fatalf("got %+v %v want %+v", got, err, c.want)
			}
		})
	}
}

func TestBootstrapOSCompatibility(t *testing.T) {
	body, err := os.ReadFile("../../../tests/testdata/bootstrap-os.txt")
	if err != nil {
		t.Fatal(err)
	}
	for line := range strings.SplitSeq(strings.TrimSpace(string(body)), "\n") {
		fields := strings.Fields(line)
		if len(fields) != 3 {
			t.Fatalf("invalid bootstrap OS fixture %q", line)
		}
		release := fmt.Sprintf("ID='%s'\nVERSION_ID=%q\n", fields[0], fields[1])
		if _, err := ParseOSRelease(release); (err == nil) != (fields[2] == "supported") {
			t.Errorf("%s %s is %s in the bootstrap, Go reported %v", fields[0], fields[1], fields[2], err)
		}
	}
}

func root(t *testing.T, content string) string {
	t.Helper()
	d := t.TempDir()
	if err := os.MkdirAll(filepath.Join(d, "etc"), 0o755); err != nil {
		t.Fatal(err)
	}
	if content != "" {
		if err := os.WriteFile(filepath.Join(d, "etc/os-release"), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return d
}

func TestDetect(t *testing.T) {
	f := NewFake()
	f.On("uname -m", Result{Stdout: []byte("aarch64\n")}, nil)
	got, err := DetectOS(root(t, "ID=ubuntu\nVERSION_ID=\"24.04\"\n"), f)
	if err != nil {
		t.Fatal(err)
	}
	if got.Arch != "aarch64" || got.Family != "debian" || got.Major != 24 {
		t.Fatalf("%+v", got)
	}
	if l := f.Lines(); len(l) != 2 || l[0] != "uname -m" || l[1] != "systemctl --version" {
		t.Fatalf("lines %v", l)
	}
}

func TestDetectNoSystemd(t *testing.T) {
	f := NewFake()
	f.On("systemctl --version", Result{ExitCode: 1}, &ExitError{Cmd: Cmd{Name: "systemctl"}, Code: 1})
	_, err := DetectOS(root(t, "ID=debian\nVERSION_ID=12\n"), f)
	if err == nil || err.Error() != "systemd is required." {
		t.Fatalf("%v", err)
	}
	f2 := NewFake()
	f2.On("systemctl --version", Result{}, errors.New("not found"))
	if _, err := DetectOS(root(t, "ID=debian\nVERSION_ID=12\n"), f2); err == nil || err.Error() != "systemd is required." {
		t.Fatalf("%v", err)
	}
}

func TestDetectErrors(t *testing.T) {
	_, err := DetectOS(root(t, ""), NewFake())
	if err == nil || err.Error() != "Cannot read /etc/os-release." {
		t.Fatalf("%v", err)
	}
	_, err = DetectOS(root(t, "ID=fedora\nVERSION_ID=40\n"), NewFake())
	if err == nil || err.Error() != "Unsupported OS: fedora 40 (supported: Ubuntu, Debian, Rocky, AlmaLinux)." {
		t.Fatalf("%v", err)
	}
}
