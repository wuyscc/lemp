// Package osinfo detects the host distribution (port of init/lib/os.sh).
package osinfo

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"meow/internal/core/sys"
)

// Info describes the host OS. Family is "debian" or "rhel".
type Info struct {
	ID, Version, Codename, Family, Arch string
	Major                               int
}

// Detect reads root+/etc/os-release, asks r for the architecture and checks
// that systemd is present.
func Detect(root string, r sys.Runner) (Info, error) {
	b, err := os.ReadFile(filepath.Join(root, "etc/os-release"))
	if err != nil {
		return Info{}, errors.New("Cannot read /etc/os-release.") //lint:ignore ST1005 message mandated by bash oracle
	}
	in, err := Parse(string(b))
	if err != nil {
		return Info{}, err
	}
	ctx := context.Background()
	res, err := r.Run(ctx, sys.Cmd{Name: "uname", Args: []string{"-m"}})
	if err != nil {
		return Info{}, fmt.Errorf("uname -m: %w", err)
	}
	in.Arch = strings.TrimSpace(string(res.Stdout))
	if _, err := r.Run(ctx, sys.Cmd{Name: "systemctl", Args: []string{"--version"}}); err != nil {
		return Info{}, errors.New("systemd is required.") //lint:ignore ST1005 message mandated by bash oracle
	}
	return in, nil
}

// Parse interprets os-release content and enforces supported distros.
func Parse(osRelease string) (Info, error) {
	kv := map[string]string{}
	for _, line := range strings.Split(osRelease, "\n") {
		line = strings.TrimSpace(line)
		k, v, ok := strings.Cut(line, "=")
		if !ok || strings.HasPrefix(line, "#") {
			continue
		}
		v = strings.TrimSpace(v)
		if len(v) >= 2 && (v[0] == '"' || v[0] == '\'') && v[len(v)-1] == v[0] {
			v = v[1 : len(v)-1]
		}
		kv[strings.TrimSpace(k)] = v
	}
	in := Info{ID: kv["ID"], Version: kv["VERSION_ID"], Codename: kv["VERSION_CODENAME"]}
	if in.ID == "" {
		in.ID = "unknown"
	}
	if in.Version == "" {
		in.Version = "0"
	}
	major, _, _ := strings.Cut(in.Version, ".")
	in.Major, _ = strconv.Atoi(major)
	switch in.ID {
	case "ubuntu":
		in.Family = "debian"
		if in.Major < 22 {
			return Info{}, errors.New("Ubuntu 22.04+ required.") //lint:ignore ST1005 message mandated by bash oracle
		}
	case "debian":
		in.Family = "debian"
		if in.Major < 11 {
			return Info{}, errors.New("Debian 11+ required.") //lint:ignore ST1005 message mandated by bash oracle
		}
	case "rocky", "almalinux", "rhel", "centos":
		in.Family = "rhel"
		if in.Major < 8 {
			return Info{}, errors.New("EL 8+ required.") //lint:ignore ST1005 message mandated by bash oracle
		}
	default:
		//lint:ignore ST1005 message mandated by bash oracle
		return Info{}, fmt.Errorf("Unsupported OS: %s %s (supported: Ubuntu, Debian, Rocky, AlmaLinux).", in.ID, in.Version)
	}
	return in, nil
}
