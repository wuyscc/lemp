//lint:file-ignore ST1005 error texts are mandated verbatim by the bash oracle (init/lib/os.sh)

// Package osinfo detects the host distribution (port of init/lib/os.sh).
package sys

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// OSInfo describes the host OS. Family is "debian" or "rhel".
type OSInfo struct {
	ID, Version, Codename, Family, Arch string
	Major                               int
}

// DetectOS reads root+/etc/os-release, asks r for the architecture and checks
// that systemd is present.
func DetectOS(root string, r Runner) (OSInfo, error) {
	b, err := NewRoot(root).ReadFile("etc/os-release")
	if err != nil {
		return OSInfo{}, errors.New("Cannot read /etc/os-release.")
	}
	in, err := ParseOSRelease(string(b))
	if err != nil {
		return OSInfo{}, err
	}
	ctx := context.Background()
	res, err := r.Run(ctx, Cmd{Name: "uname", Args: []string{"-m"}})
	if err != nil {
		return OSInfo{}, fmt.Errorf("uname -m: %w", err)
	}
	in.Arch = strings.TrimSpace(string(res.Stdout))
	if _, err := r.Run(ctx, Cmd{Name: "systemctl", Args: []string{"--version"}}); err != nil {
		return OSInfo{}, errors.New("systemd is required.")
	}
	return in, nil
}

// ParseOSRelease interprets os-release content and enforces supported distros.
func ParseOSRelease(osRelease string) (OSInfo, error) {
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
	in := OSInfo{ID: kv["ID"], Version: kv["VERSION_ID"], Codename: kv["VERSION_CODENAME"]}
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
			return OSInfo{}, errors.New("Ubuntu 22.04+ required.")
		}
	case "debian":
		in.Family = "debian"
		if in.Major < 11 {
			return OSInfo{}, errors.New("Debian 11+ required.")
		}
	case "rocky", "almalinux", "rhel", "centos":
		in.Family = "rhel"
		if in.Major < 8 {
			return OSInfo{}, errors.New("EL 8+ required.")
		}
	default:
		return OSInfo{}, fmt.Errorf("Unsupported OS: %s %s (supported: Ubuntu, Debian, Rocky, AlmaLinux).", in.ID, in.Version)
	}
	return in, nil
}
