package cli

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"syscall"

	"github.com/spf13/cobra"

	"meow/internal/core/fsx"
	"meow/internal/core/sys"
)

const (
	diskFailBytes = 200 * 1024 * 1024
	diskWarnBytes = 1024 * 1024 * 1024
)

// statfs returns available bytes for unprivileged users on path.
// Overridden in unit tests.
var statfs = func(path string) (uint64, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, err
	}
	return uint64(st.Bavail) * uint64(st.Bsize), nil
}

func newDoctorCmd(h Host) *cobra.Command {
	return &cobra.Command{
		Use:     "doctor",
		Short:   "check OS, ports, disk space, and stack health",
		GroupID: groupInfo,
		Args:    cobra.NoArgs,
		RunE: cliRunOptionalRoot(h, func(e *cliEnv, _ []string) error {
			return e.runDoctor()
		}),
	}
}

func (e *cliEnv) runDoctor() error {
	failed := false

	if _, err := e.stack.EnsureDistro(); err != nil {
		e.ui.Fail(err)
		failed = true
	} else {
		e.ui.OK("OS: %s %s (%s, %s), systemd ok", e.stack.Info.ID, e.stack.Info.Version, e.stack.Info.Family, e.stack.Info.Arch)
	}

	root := fsx.NewRoot(e.root)
	if !e.checkDisk(root.String(), "/") {
		failed = true
	}
	wwwPath := root.Path("var/www")
	if _, err := os.Stat(wwwPath); err == nil {
		if !e.checkDisk(wwwPath, "/var/www") {
			failed = true
		}
	}

	if _, err := os.Stat(e.state.File()); err != nil {
		e.checkPreInstallPorts()
	} else {
		env, err := e.state.LoadEnv()
		if err != nil {
			e.ui.Fail(err)
			failed = true
		} else {
			if !e.checkServiceActive("nginx") {
				failed = true
			}
			if !e.checkConfigTest("nginx") {
				failed = true
			}
			if env.DB.Service != "" {
				if !e.checkServiceActive(env.DB.Service) {
					failed = true
				}
			}
			for _, p := range env.PHP {
				if p.FPMService != "" && !e.checkServiceActive(p.FPMService) {
					failed = true
				}
				if p.FPMBin != "" && !e.checkConfigTest(p.FPMBin) {
					failed = true
				}
			}
		}
	}

	if failed {
		return errors.New("doctor found one or more issues")
	}
	return nil
}

func (e *cliEnv) checkDisk(path, label string) bool {
	free, err := statfs(path)
	if err != nil {
		e.ui.Warn("Disk %s: %v", label, err)
		return true
	}
	if free < diskFailBytes {
		e.ui.Fail(fmt.Errorf("disk %s has only %s free (need >= 200 MB)", label, formatBytes(free)))
		return false
	}
	if free < diskWarnBytes {
		e.ui.Warn("Disk %s has %s free (< 1 GB recommended)", label, formatBytes(free))
		return true
	}
	e.ui.OK("Disk %s: %s free", label, formatBytes(free))
	return true
}

func (e *cliEnv) checkPreInstallPorts() {
	res, err := e.runner.Run(e.ctx, sys.Cmd{Name: "ss", Args: []string{"-tlnp"}})
	if err != nil {
		e.ui.Warn("Could not check ports 80/443: %v", err)
		return
	}
	out := string(res.Stdout)
	busy := false
	for _, port := range []int{80, 443} {
		if portListening(out, port) {
			e.ui.Warn("Port %d is already in use", port)
			busy = true
		}
	}
	if !busy {
		e.ui.OK("Ports 80 and 443 are free")
	}
}

func (e *cliEnv) checkServiceActive(unit string) bool {
	if e.stack.Svc.Active(e.ctx, unit) {
		e.ui.OK("%s service is active", unit)
		return true
	}
	e.ui.Fail(fmt.Errorf("%s service is not active", unit))
	return false
}

func (e *cliEnv) checkConfigTest(bin string) bool {
	if _, err := e.runner.Run(e.ctx, sys.Cmd{Name: bin, Args: []string{"-t"}}); err != nil {
		e.ui.Fail(fmt.Errorf("%s -t failed: %w", bin, err))
		return false
	}
	e.ui.OK("%s -t passed", bin)
	return true
}

func portListening(ssOut string, port int) bool {
	suffix := ":" + strconv.Itoa(port)
	for i, line := range strings.Split(ssOut, "\n") {
		if i == 0 {
			continue
		}
		f := strings.Fields(line)
		if len(f) >= 4 && strings.HasSuffix(f[3], suffix) {
			return true
		}
	}
	return false
}

func formatBytes(b uint64) string {
	const (
		mb = 1024 * 1024
		gb = 1024 * mb
	)
	if b >= gb {
		return fmt.Sprintf("%.1f GB", float64(b)/float64(gb))
	}
	return fmt.Sprintf("%d MB", b/mb)
}
