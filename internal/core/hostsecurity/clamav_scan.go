package hostsecurity

import (
	"bytes"
	"context"
	"crypto/rand"
	"io"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"meow/internal/core/hostunit"
	"meow/internal/core/isolation"
)

const maxClamOutput = 64 << 10

// holdClamOutput consumes the entire pipe while limiting retained output.
type holdClamOutput struct {
	b         bytes.Buffer
	truncated bool
}

func (w *holdClamOutput) Write(p []byte) (int, error) {
	n := min(maxClamOutput-w.b.Len(), len(p))
	_, _ = w.b.Write(p[:n])
	w.truncated = w.truncated || n < len(p)
	return len(p), nil
}

type clamScanResult struct {
	failed   bool
	detected bool
	limited  bool
	findings []string
}

func clamScannerSpec(site isolation.Entry, path, extra, parent string) hostunit.UnitSpec {
	properties := []string{"User=" + strconv.Itoa(site.UID), "Group=" + strconv.Itoa(site.GID),
		"PrivateNetwork=yes", "PrivateTmp=yes", "ProtectSystem=strict", "ProtectHome=yes",
		"NoNewPrivileges=yes", "MemoryMax=2G", "Nice=10"}
	if parent != "" {
		// All managed workers use Type=exec. The scanner follows the parent
		// lifetime and stops first when systemd stops the worker.
		properties = append(properties, "BindsTo="+parent, "After="+parent)
	}
	command := []string{"/usr/bin/clamscan", "--recursive", "--infected", "--bytecode-unsigned=no",
		"--follow-dir-symlinks=0", "--follow-file-symlinks=0", "--cross-fs=no",
		"--max-filesize=25M", "--max-scansize=100M", "--alert-exceeds-max=yes"}
	if extra != "" {
		command = append(command, "--database="+filepath.Clean(extra))
	} else {
		command = append(command, "--official-db-only=yes")
	}
	return hostunit.UnitSpec{
		Unit: "meow-clamscan-" + rand.Text() + ".service", ServiceType: "exec", RuntimeMax: 30 * time.Minute,
		TimeoutStop: 5 * time.Second, StopOnCancel: true,
		Properties: properties, Env: []string{"LC_ALL=C", "HOME=/tmp"}, Command: append(command, "--", path),
	}
}

func (c clamManager) runClamScan(ctx context.Context, site isolation.Entry, path, provider, extra, parent string) clamScanResult {
	var output holdClamOutput
	spec := clamScannerSpec(site, path, extra, parent)
	spec.Stdout = &output
	spec.Stderr = io.Discard
	result, err := (hostunit.Runner{Sys: c.Runner}).RunSync(ctx, spec)
	if output.b.Len() == 0 {
		_, _ = output.Write(result.Stdout)
	}
	return summarizeClamScan(output.b.String(), provider, result.ExitCode, err != nil, output.truncated)
}

func summarizeClamScan(output, provider string, exitCode int, failed, truncated bool) clamScanResult {
	r := clamScanResult{failed: (failed && exitCode != 1) || exitCode > 1, limited: truncated}
	scanned, infected := -1, -1
	for line := range strings.SplitSeq(output, "\n") {
		line = strings.TrimSpace(line)
		switch {
		case strings.HasSuffix(line, " FOUND"):
			if strings.Contains(line, "Heuristics.Limits.Exceeded") {
				r.limited = true
				continue
			}
			r.detected = true
			if len(r.findings) < 20 {
				line = strings.Map(func(r rune) rune {
					if r < ' ' || r == 0x7f {
						return ' '
					}
					return r
				}, line)
				if len(line) > 512 {
					line = line[:512]
				}
				r.findings = append(r.findings, provider+": "+line)
			} else {
				r.limited = true
			}
		case strings.HasPrefix(line, "Scanned files:"):
			scanned = clamCount(line)
		case strings.HasPrefix(line, "Infected files:"):
			infected = clamCount(line)
		case strings.HasPrefix(line, "Total errors:"):
			if clamCount(line) != 0 {
				r.failed = true
			}
		}
	}
	if (scanned < 0 || infected < 0) && !truncated {
		// A dead worker or broken database must never appear as a clean scan.
		r.failed = true
	}
	if scanned == 0 {
		r.limited = true
	}
	if infected > 0 && !r.limited {
		r.detected = true
	}
	return r
}

func clamCount(line string) int {
	_, value, _ := strings.Cut(line, ":")
	n, err := strconv.Atoi(strings.TrimSpace(value))
	if err != nil || n < 0 {
		return -1
	}
	return n
}
