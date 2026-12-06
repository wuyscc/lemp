package ui

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

var (
	maskPass = regexp.MustCompile(`([Pp][Aa][Ss][Ss][A-Za-z_]*[=: ]+)[^ ]+`)
	maskApr1 = regexp.MustCompile(`\$apr1\$[^ :]*`)
)

func mask(s string) string {
	return maskApr1.ReplaceAllString(maskPass.ReplaceAllString(s, "${1}***"), "***")
}

// DebugReport writes a masked debug report and returns its path ("" if none
// was written). Only one report is written per UI.
func (u *UI) DebugReport(reason string) string {
	return u.DebugReportFailed(reason, "")
}

// DebugReportFailed is DebugReport with a "failed command:" line.
func (u *UI) DebugReportFailed(reason, failed string) string {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.debugDone {
		return ""
	}
	now := u.o.Now()
	v := u.o.Version
	if v == "" {
		v = "?"
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "meow %s  %s\n", v, now.Format("2006-01-02 15:04:05"))
	fmt.Fprintf(&sb, "reason: %s\n", reason)
	if failed != "" {
		fmt.Fprintf(&sb, "failed command: %s\n", failed)
	}
	if u.o.LogPath != "" {
		fmt.Fprintf(&sb, "\n--- last 100 lines of %s\n", u.o.LogPath)
		if b, err := os.ReadFile(u.o.LogPath); err == nil {
			sb.WriteString(tailLines(string(b), 100))
		}
	}
	path := filepath.Join(u.o.DebugDir, "meow-lemp-debug-"+now.Format("20060102-150405")+".log")
	if err := os.WriteFile(path, []byte(mask(sb.String())), 0o600); err != nil {
		return ""
	}
	_ = os.Chmod(path, 0o600)
	u.debugDone = true
	fmt.Fprintf(u.o.Err, "  %sDebug report: %s (passwords masked; attach it when reporting a problem)%s\n", u.dim, path, u.rst)
	return path
}
