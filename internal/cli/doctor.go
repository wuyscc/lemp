package cli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/spf13/cobra"

	"meow/internal/core/isolation"
	"meow/internal/core/packages"
	"meow/internal/core/stack"
	"meow/internal/core/stack/nginx"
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
	cmd := &cobra.Command{
		Use:   "doctor",
		Short: "check the OS, ports, disk space and stack health",
		Long: `Run read-only checks on the OS, ports 80 and 443, free disk space and the
installed stack, and report anything that needs attention. It changes
nothing and works without root, though sudo lets it read every file it checks.`,
		Example: `  meow doctor
  meow doctor --json`,
		GroupID: groupInfo,
		Args:    cobra.NoArgs,
	}
	jsonOut := cmd.Flags().Bool("json", false, "output as JSON")
	cmd.RunE = cliRunOptionalRoot(h, func(e *cliEnv, _ []string) error {
		return e.runDoctor(*jsonOut)
	})
	return cmd
}

type doctorCheckJSON struct {
	Name    string `json:"name"`
	Status  string `json:"status"`
	Message string `json:"message"`
}

type doctorJSON struct {
	OK     bool              `json:"ok"`
	Checks []doctorCheckJSON `json:"checks"`
}

type doctorReporter struct {
	e       *cliEnv
	jsonOut bool
	checks  []doctorCheckJSON
	failed  bool
}

func (r *doctorReporter) ok(name, format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	if r.jsonOut {
		r.checks = append(r.checks, doctorCheckJSON{Name: name, Status: "ok", Message: msg})
		return
	}
	r.e.ui.OK("%s", msg)
}

func (r *doctorReporter) warn(name, format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	if r.jsonOut {
		r.checks = append(r.checks, doctorCheckJSON{Name: name, Status: "warn", Message: msg})
		return
	}
	r.e.ui.Warn("%s", msg)
}

func (r *doctorReporter) fail(name string, err error) {
	r.failed = true
	if r.jsonOut {
		r.checks = append(r.checks, doctorCheckJSON{Name: name, Status: "fail", Message: err.Error()})
		return
	}
	r.e.ui.Fail(err)
}

func (e *cliEnv) runDoctor(jsonOut bool) error {
	rep := &doctorReporter{
		e:       e,
		jsonOut: jsonOut,
		checks:  []doctorCheckJSON{},
	}

	if _, err := e.stack.EnsureDistro(); err != nil {
		rep.fail("os", err)
	} else {
		rep.ok("os", "OS: %s %s (%s, %s), systemd ok", e.stack.Info.ID, e.stack.Info.Version, e.stack.Info.Family, e.stack.Info.Arch)
	}

	root := sys.NewRoot(e.root)
	e.checkDisk(rep, root.String(), "/")
	meowHome := isolation.Home(e.root)
	if _, err := os.Stat(meowHome); err == nil {
		e.checkDisk(rep, meowHome, isolation.Home(""))
	}

	if _, err := os.Stat(e.state.File()); err != nil {
		e.checkPreInstallPorts(rep)
	} else {
		env, err := e.state.LoadEnv()
		if err != nil {
			rep.fail("state", err)
		} else {
			e.checkServiceActive(rep, "nginx")
			e.checkConfigTest(rep, "nginx")
			if dbSvc := stack.DBServiceUnit(env); dbSvc != "" {
				e.checkServiceActive(rep, dbSvc)
			}
			for _, p := range env.PHP {
				if fpmSvc := stack.PHPServiceUnit(e.stack.Distro, p); fpmSvc != "" {
					e.checkServiceActive(rep, fpmSvc)
				}
				if p.FPMBin != "" {
					e.checkConfigTest(rep, p.FPMBin)
				}
			}
			ngxLayout := nginx.Layout{Dir: env.NginxConfDir}
			if env.NginxConfDir == "" {
				ngxLayout = nginx.At(e.root)
			}
			if _, err := os.Stat(ngxLayout.VhostDir()); err == nil {
				if _, err := os.Stat(ngxLayout.Vhost("default")); err == nil {
					rep.warn("nginx_default_vhost", "stock %s is still present; run 'meow update' or remove it", ngxLayout.Vhost("default"))
				}
				if _, err := os.Stat(ngxLayout.DefaultVhost()); errors.Is(err, os.ErrNotExist) {
					rep.warn("nginx_fallback_vhost", "%s fallback vhost is missing; run 'meow update' to create it", ngxLayout.DefaultVhost())
				}
			}
			if _, err := os.Stat(root.Path("etc/systemd/system/meow-panel.service")); err == nil {
				e.checkServiceActive(rep, "meow-helper")
				e.checkServiceActive(rep, "meow-panel")
				sockPath := root.Path("run/lemp/helper.sock")
				if fi, err := os.Stat(sockPath); err != nil || fi.Mode()&os.ModeSocket == 0 {
					rep.fail("helper_socket", fmt.Errorf("helper socket %s is not available", sockPath))
				} else {
					rep.ok("helper_socket", "helper socket %s is listening", filepath.Clean("/run/lemp/helper.sock"))
				}
			}
			e.checkSecurity(rep)
			e.checkAdvisories(rep)
		}
	}

	if jsonOut {
		if err := writeJSON(e.out, doctorJSON{OK: !rep.failed, Checks: rep.checks}); err != nil {
			return err
		}
	}
	if rep.failed {
		return errors.New("doctor found one or more issues")
	}
	return nil
}

func (e *cliEnv) checkDisk(rep *doctorReporter, path, label string) {
	name := "disk:" + label
	free, err := statfs(path)
	if err != nil {
		rep.warn(name, "Disk %s: %v", label, err)
		return
	}
	if free < diskFailBytes {
		rep.fail(name, fmt.Errorf("disk %s has only %s free (need >= 200 MB)", label, formatBytes(free)))
		return
	}
	if free < diskWarnBytes {
		rep.warn(name, "Disk %s has %s free (< 1 GB recommended)", label, formatBytes(free))
		return
	}
	rep.ok(name, "Disk %s: %s free", label, formatBytes(free))
}

func (e *cliEnv) checkPreInstallPorts(rep *doctorReporter) {
	res, err := e.runner.Run(e.ctx, sys.Cmd{Name: "ss", Args: []string{"-tlnp"}})
	if err != nil {
		rep.warn("ports", "Could not check ports 80/443: %v", err)
		return
	}
	out := string(res.Stdout)
	busy := false
	for _, port := range []int{80, 443} {
		if portListening(out, port) {
			rep.warn("ports", "Port %d is already in use", port)
			busy = true
		}
	}
	if !busy {
		rep.ok("ports", "Ports 80 and 443 are free")
	}
}

func (e *cliEnv) checkServiceActive(rep *doctorReporter, unit string) {
	name := "service:" + unit
	if e.stack.Svc.Active(e.ctx, unit) {
		rep.ok(name, "%s service is active", unit)
		return
	}
	rep.fail(name, fmt.Errorf("%s service is not active", unit))
}

func (e *cliEnv) checkConfigTest(rep *doctorReporter, bin string) {
	name := "config:" + filepath.Base(bin)
	if _, err := e.runner.Run(e.ctx, sys.Cmd{Name: bin, Args: []string{"-t"}}); err != nil {
		rep.fail(name, fmt.Errorf("%s -t failed: %w", bin, err))
		return
	}
	rep.ok(name, "%s -t passed", bin)
}

func (e *cliEnv) checkSecurity(rep *doctorReporter) {
	if e.stack.Svc.Active(e.ctx, "fail2ban") {
		rep.ok("fail2ban", "fail2ban service is active")
	} else {
		rep.warn("fail2ban", "fail2ban is not active; run 'meow security harden' to enable it")
	}

	if e.stack.Distro == nil {
		return
	}
	active, detail, err := e.stack.Distro.FirewallStatus(e.ctx)
	if err != nil {
		rep.warn("firewall", "Could not check firewall status: %v", err)
		return
	}
	if active {
		rep.ok("firewall", "%s", detail)
		return
	}
	rep.warn("firewall", "%s; run 'meow security harden' to enable it", detail)
}

func (e *cliEnv) checkAdvisories(rep *doctorReporter) {
	st, err := packages.New(packages.Options{Root: e.root}).Status()
	if err != nil {
		if os.IsPermission(err) {
			rep.warn("advisories", "Could not read cached advisory status (run with sudo): %v", err)
			return
		}
		rep.warn("advisories", "Could not read cached advisory status: %v", err)
		return
	}
	if st.Advisories == nil {
		rep.ok("advisories", "No advisory check cached yet; run 'meow packages list'")
		return
	}
	s := st.Advisories.Summary
	if s.Critical > 0 || s.KEV > 0 || s.High > 0 || s.EOL > 0 {
		var counts []string
		if s.Critical > 0 {
			counts = append(counts, fmt.Sprintf("%d critical", s.Critical))
		}
		if s.High > 0 {
			counts = append(counts, fmt.Sprintf("%d high", s.High))
		}
		if s.KEV > 0 {
			counts = append(counts, fmt.Sprintf("%d KEV", s.KEV))
		}
		if s.EOL > 0 {
			counts = append(counts, fmt.Sprintf("%d EOL", s.EOL))
		}
		rep.warn("advisories", "Security advisories found (%s); run 'meow packages list'", strings.Join(counts, ", "))
		return
	}
	if st.Advisories.Error != "" && st.Advisories.FeedGeneratedAt.IsZero() {
		rep.warn("advisories", "Initial advisory feed sync failed (%s); run 'meow packages list'", st.Advisories.Error)
		return
	}
	rep.ok("advisories", "No known CVEs in LEMP core components")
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
