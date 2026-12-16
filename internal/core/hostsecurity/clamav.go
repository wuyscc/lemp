package hostsecurity

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"meow/internal/core/hostlock"
	"meow/internal/core/isolation"
)

const (
	clamConfigPath = Dir + "/clamav.json"
	clamStateDir   = "/var/lib/lemp/clamav"
	clamDailyTimer = clamDailyUnit + ".timer"
	clamTimerFile  = "/etc/systemd/system/" + clamDailyTimer
	clamDailyFile  = "/etc/systemd/system/" + clamDailyUnit + ".service"
)

const maxClamDailyTimes = 12

type clamManager struct {
	hostOps
}

func (m Manager) clam() clamManager {
	return clamManager{m.ops()}
}

func (c clamManager) ensureClamStateDir() error {
	dir := c.path(clamStateDir)
	if err := os.MkdirAll(filepath.Dir(dir), 0755); err != nil {
		return err
	}
	created := false
	if err := os.Mkdir(dir, 0711); err == nil {
		created = true
	} else if !errors.Is(err, os.ErrExist) {
		return err
	}
	f, err := os.OpenFile(dir, os.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	// Older panel jobs created this parent with the console directory's
	// private mode, blocking the unprivileged validator and site scanners.
	if created || info.Mode().Perm() == 0700 {
		return f.Chmod(0711)
	}
	return nil
}

type ClamAVScanTime struct {
	Hour   int `json:"hour"`
	Minute int `json:"minute"`
}

type ClamAVConfig struct {
	Daily       bool             `json:"daily"`
	Hour        int              `json:"hour"`
	Minute      int              `json:"minute"`
	Times       []ClamAVScanTime `json:"times,omitempty"`
	InterServer bool             `json:"interserver"`
	LMD         bool             `json:"lmd"`
}

type ClamAVFeed struct {
	ID        string     `json:"id"`
	Enabled   bool       `json:"enabled"`
	UpdatedAt *time.Time `json:"updated_at,omitempty"`
	CheckedAt *time.Time `json:"checked_at,omitempty"`
	Status    string     `json:"status"`
	Error     string     `json:"error,omitempty"`
	Signed    bool       `json:"signed"`
}

type ClamAVReport struct {
	Job      string    `json:"job,omitempty"`
	Domain   string    `json:"domain"`
	At       time.Time `json:"at"`
	Status   string    `json:"status"`
	Findings []string  `json:"findings"`
	Error    string    `json:"error,omitempty"`
}

type ClamAVStatus struct {
	Installed      bool                  `json:"installed"`
	Version        string                `json:"version"`
	Config         ClamAVConfig          `json:"config"`
	Feeds          []ClamAVFeed          `json:"feeds"`
	Reports        []ClamAVReportSummary `json:"reports"`
	Jobs           []ClamAVJob           `json:"jobs"`
	ScanRunning    bool                  `json:"scan_running"`
	UpdateRunning  bool                  `json:"update_running"`
	InstallRunning bool                  `json:"install_running"`
}

func normalizeClamTimes(cfg ClamAVConfig) ([]ClamAVScanTime, error) {
	if len(cfg.Times) > maxClamDailyTimes {
		return nil, validationFieldError("times", fmt.Sprintf("at most %d daily scan times are supported", maxClamDailyTimes))
	}
	raw := cfg.Times
	if len(raw) == 0 {
		raw = []ClamAVScanTime{{Hour: cfg.Hour, Minute: cfg.Minute}}
	}
	seen := make(map[int]bool, len(raw))
	out := make([]ClamAVScanTime, 0, len(raw))
	for _, t := range raw {
		if t.Hour < 0 || t.Hour > 23 {
			return nil, validationFieldError("hour", "scan time must be a valid hour and minute")
		}
		if t.Minute < 0 || t.Minute > 59 {
			return nil, validationFieldError("minute", "scan time must be a valid hour and minute")
		}
		key := t.Hour*60 + t.Minute
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, t)
	}
	slices.SortFunc(out, func(a, b ClamAVScanTime) int {
		if a.Hour != b.Hour {
			return a.Hour - b.Hour
		}
		return a.Minute - b.Minute
	})
	return out, nil
}

func (c clamManager) clamConfig() (ClamAVConfig, error) {
	cfg := ClamAVConfig{Hour: 3, Times: []ClamAVScanTime{{Hour: 3, Minute: 0}}}
	data, err := os.ReadFile(c.path(clamConfigPath))
	if errors.Is(err, os.ErrNotExist) {
		return cfg, nil
	}
	if err != nil {
		return cfg, err
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		return cfg, fmt.Errorf("read ClamAV settings: %w", err)
	}
	if len(cfg.Times) == 0 {
		cfg.Times = []ClamAVScanTime{{Hour: cfg.Hour, Minute: cfg.Minute}}
	} else {
		cfg.Hour, cfg.Minute = cfg.Times[0].Hour, cfg.Times[0].Minute
	}
	return cfg, nil
}

func (c clamManager) clamLock(ctx context.Context) (context.Context, func(), error) {
	// Each worker acquires at most one site lifecycle lock at a time.
	spec := hostlock.Spec{Path: hostlock.Path(c.Root, "clamav"), Label: "ClamAV scanning and updates", Rank: hostlock.RankSite - 1}
	return hostlock.Acquire(ctx, spec, hostlock.Options{Wait: 3 * time.Second})
}

func (m Manager) ClamAV(ctx context.Context) (ClamAVStatus, error) {
	return m.clam().status(ctx)
}

func (c clamManager) status(ctx context.Context) (ClamAVStatus, error) {
	jobs, err := c.clamJobs(ctx)
	if err != nil {
		return ClamAVStatus{}, err
	}
	cfg, err := c.clamConfig()
	if err != nil {
		return ClamAVStatus{}, err
	}
	version, versionErr := c.run(ctx, "clamscan", "--version")
	reports, err := c.clamReportSummaries("")
	if err != nil {
		return ClamAVStatus{}, err
	}
	st := ClamAVStatus{
		Installed: versionErr == nil, Version: strings.TrimSpace(version), Config: cfg,
		Reports: reports, Feeds: c.clamFeeds(cfg, time.Now().UTC()), Jobs: jobs,
	}
	for _, job := range jobs {
		if job.State != clamJobRunning {
			continue
		}
		switch job.Kind {
		case clamScan, clamDaily:
			st.ScanRunning = true
		case clamUpdate:
			st.UpdateRunning = true
		case clamInstall:
			st.InstallRunning = true
		}
	}
	return st, nil
}

func (m Manager) ConfigureClamAV(ctx context.Context, cfg ClamAVConfig) error {
	return m.clam().configure(ctx, cfg)
}

func (c clamManager) configure(ctx context.Context, cfg ClamAVConfig) error {
	times, err := normalizeClamTimes(cfg)
	if err != nil {
		return err
	}
	cfg.Times = times
	cfg.Hour, cfg.Minute = times[0].Hour, times[0].Minute
	bin, err := c.meowBinary("ClamAV jobs require Meow at its system install path")
	if err != nil {
		return err
	}
	ctx, unlock, err := c.clamLock(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	oldTimer, err := c.owned(clamTimerFile)
	if err != nil {
		return fmt.Errorf("read ClamAV timer: %w", err)
	}
	oldUnit, err := c.owned(clamDailyFile)
	if err != nil {
		return fmt.Errorf("read ClamAV service: %w", err)
	}
	previousCfg, err := c.clamConfig()
	if err != nil {
		return err
	}
	data, err := json.Marshal(cfg)
	if err != nil {
		return err
	}

	var calendars strings.Builder
	for _, t := range cfg.Times {
		fmt.Fprintf(&calendars, "OnCalendar=*-*-* %02d:%02d:00\n", t.Hour, t.Minute)
	}
	timer := managed + "[Unit]\nDescription=Daily Meow ClamAV scan\n[Timer]\n" +
		calendars.String() + "Persistent=true\n[Install]\nWantedBy=timers.target\n"
	unit := managed + "[Unit]\nDescription=Meow ClamAV scan of managed sites\n" +
		"[Service]\nType=exec\nRuntimeMaxSec=1h\n" +
		"ExecStart=" + strings.Join(clamWorkerCommand(bin, clamDaily, ""), " ") + "\n"
	apply := func(timer, unit string, active bool) error {
		if !active {
			if oldTimer != "" {
				if _, err := c.run(ctx, "systemctl", "disable", "--now", clamDailyTimer); err != nil {
					return fmt.Errorf("disable ClamAV timer: %w", err)
				}
			}
			return errors.Join(c.remove(clamTimerFile), c.remove(clamDailyFile))
		}
		if err := c.write(clamDailyFile, []byte(unit), 0644); err != nil {
			return fmt.Errorf("write ClamAV service: %w", err)
		}
		if err := c.write(clamTimerFile, []byte(timer), 0644); err != nil {
			return fmt.Errorf("write ClamAV timer: %w", err)
		}
		if _, err := c.run(ctx, "systemctl", "daemon-reload"); err != nil {
			return fmt.Errorf("reload systemd units: %w", err)
		}
		if _, err := c.run(ctx, "systemctl", "enable", clamDailyTimer); err != nil {
			return fmt.Errorf("enable ClamAV timer: %w", err)
		}
		if _, err := c.run(ctx, "systemctl", "restart", clamDailyTimer); err != nil {
			return fmt.Errorf("restart ClamAV timer: %w", err)
		}
		return nil
	}
	if err := apply(timer, unit, cfg.Daily); err != nil {
		if !previousCfg.Daily && cfg.Daily {
			_, _ = c.run(ctx, "systemctl", "disable", "--now", clamDailyTimer)
		}
		return errors.Join(err, apply(oldTimer, oldUnit, previousCfg.Daily && oldTimer != "" && oldUnit != ""))
	}
	if err := c.write(clamConfigPath, data, 0600); err != nil {
		if !previousCfg.Daily && cfg.Daily {
			_, _ = c.run(ctx, "systemctl", "disable", "--now", clamDailyTimer)
		}
		return errors.Join(fmt.Errorf("write ClamAV settings: %w", err), apply(oldTimer, oldUnit, previousCfg.Daily && oldTimer != "" && oldUnit != ""))
	}
	return nil
}

func (c clamManager) clamSite(domain string) (isolation.Entry, error) {
	if _, err := isolation.PathsFor(c.Root, domain); err != nil {
		return isolation.Entry{}, err
	}
	entry, found, err := isolation.RegistryAt(c.Root).Get(domain)
	if err != nil {
		return entry, err
	}
	if !found || entry.State != isolation.StateActive {
		return entry, validationFieldError("domain", "only active managed sites can be scanned")
	}
	return entry, nil
}

// ScanClamAV scans one active managed site or all active managed sites.
func (m Manager) ScanClamAV(ctx context.Context, domain string) error {
	return m.clam().scanClamWithLock(ctx, domain, "", "")
}

func (c clamManager) scanClamWithLock(ctx context.Context, domain, parent, job string) error {
	ctx, release, err := c.clamLock(ctx)
	if err != nil {
		return err
	}
	defer release()
	return c.scanClamAV(ctx, domain, parent, job)
}

func (c clamManager) scanClamAV(ctx context.Context, domain, parent, job string) error {
	cfg, err := c.clamConfig()
	if err != nil {
		return err
	}
	if cfg.InterServer || cfg.LMD {
		if err := c.ensureClamStateDir(); err != nil {
			return fmt.Errorf("prepare supplemental signature directory: %w", err)
		}
	}
	var sites []isolation.Entry
	if domain != "" {
		site, err := c.clamSite(domain)
		if err != nil {
			return err
		}
		sites = []isolation.Entry{site}
	} else {
		sites, err = isolation.RegistryAt(c.Root).List()
		if err != nil {
			return err
		}
	}

	failed := 0
	for _, site := range sites {
		if site.State != isolation.StateActive {
			continue
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		clamProgress(ctx, "Scanning "+site.Domain)
		report := c.scanClamSite(ctx, site, cfg, parent)
		report.Job = job
		if err := c.saveClamReport(report); err != nil {
			return err
		}
		clamProgress(ctx, site.Domain+": "+report.Status)
		if report.Status == "error" {
			failed++
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if failed > 0 {
		return fmt.Errorf("ClamAV could not complete %d site scan(s)", failed)
	}
	return nil
}

func (c clamManager) scanClamSite(ctx context.Context, site isolation.Entry, cfg ClamAVConfig, parent string) ClamAVReport {
	report := ClamAVReport{Domain: site.Domain, At: time.Now().UTC(), Status: "error", Findings: []string{}}
	path, err := isolation.PathsFor(c.Root, site.Domain)
	if err != nil || site.UID < 1 || site.GID < 1 {
		report.Error = "The site has no valid isolation identity."
		return report
	}
	// Serialize with site deletion or account replacement, then verify the
	// UID and code tree again before running the scanner as that user.
	ctx, release, err := isolation.LockLifecycleWithin(ctx, c.Root, site.Domain, time.Second)
	if err != nil {
		report.Error = "The site is changing or its lifecycle lock is unavailable."
		return report
	}
	defer release()
	revalidated, found, err := isolation.RegistryAt(c.Root).Get(site.Domain)
	if err != nil || !found || revalidated.ID != site.ID || revalidated.UID != site.UID ||
		revalidated.GID != site.GID || revalidated.State != isolation.StateActive {
		report.Error = "The site's isolation identity changed."
		return report
	}
	info, err := os.Lstat(path.Code)
	if err != nil || !info.IsDir() {
		report.Error = "The site code directory is unavailable or is a symlink."
		return report
	}

	failed, limited, detected, stale := false, false, false, false
	for _, provider := range c.clamFeeds(cfg, report.At) {
		if ctx.Err() != nil {
			failed = true
			break
		}
		if !provider.Enabled {
			continue
		}
		var extra string
		if provider.ID != "talos" {
			extra = c.path(clamStateDir + "/feeds/" + provider.ID + "/current")
			if st, err := os.Stat(extra); err != nil || !st.IsDir() {
				failed = true
				continue
			}
		}
		stale = stale || provider.Status == "stale"
		result := c.runClamScan(ctx, site, path.Code, provider.ID, extra, parent)
		failed = failed || result.failed
		limited = limited || result.limited
		detected = detected || result.detected
		report.Findings = append(report.Findings, result.findings...)
	}
	switch {
	case failed:
		report.Error = "One or more enabled signature sources could not complete the scan."
	case limited:
		report.Status = "limited"
		report.Error = "The scan hit a resource or output limit."
	case detected:
		report.Status = "detected"
	case stale:
		report.Status = "limited"
		report.Error = "An enabled signature source is stale."
	default:
		report.Status = "clean"
	}
	return report
}
