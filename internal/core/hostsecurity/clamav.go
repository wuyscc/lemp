package hostsecurity

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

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

type ClamAVConfig struct {
	Daily       bool `json:"daily"`
	Hour        int  `json:"hour"`
	Minute      int  `json:"minute"`
	InterServer bool `json:"interserver"`
	LMD         bool `json:"lmd"`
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
	Domain   string    `json:"domain"`
	At       time.Time `json:"at"`
	Status   string    `json:"status"`
	Findings []string  `json:"findings"`
	Error    string    `json:"error,omitempty"`
}

type ClamAVStatus struct {
	Installed      bool           `json:"installed"`
	Version        string         `json:"version"`
	Config         ClamAVConfig   `json:"config"`
	Feeds          []ClamAVFeed   `json:"feeds"`
	Reports        []ClamAVReport `json:"reports"`
	Jobs           []ClamAVJob    `json:"jobs"`
	ScanRunning    bool           `json:"scan_running"`
	UpdateRunning  bool           `json:"update_running"`
	InstallRunning bool           `json:"install_running"`
}

func (m Manager) clamConfig() (ClamAVConfig, error) {
	cfg := ClamAVConfig{Hour: 3}
	data, err := os.ReadFile(m.path(clamConfigPath))
	if errors.Is(err, os.ErrNotExist) {
		return cfg, nil
	}
	if err != nil {
		return cfg, err
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		return cfg, fmt.Errorf("read ClamAV settings: %w", err)
	}
	return cfg, nil
}

func (m Manager) clamLock(ctx context.Context) (context.Context, func(), error) {
	// Each worker acquires at most one site lifecycle lock at a time.
	spec := hostlock.Spec{Path: hostlock.Path(m.Root, "clamav"), Label: "ClamAV scanning and updates", Rank: hostlock.RankSite - 1}
	return hostlock.Acquire(ctx, spec, hostlock.Options{Wait: 3 * time.Second})
}

func (m Manager) ClamAV(ctx context.Context) (ClamAVStatus, error) {
	jobs, err := m.clamJobs(ctx)
	if err != nil {
		return ClamAVStatus{}, err
	}
	cfg, err := m.clamConfig()
	if err != nil {
		return ClamAVStatus{}, err
	}
	version, versionErr := m.run(ctx, "clamscan", "--version")
	reports, err := m.clamReports(time.Now().UTC())
	if err != nil {
		return ClamAVStatus{}, err
	}
	st := ClamAVStatus{
		Installed: versionErr == nil, Version: strings.TrimSpace(version), Config: cfg,
		Reports: reports, Feeds: m.clamFeeds(cfg, time.Now().UTC()), Jobs: jobs,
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
	if cfg.Hour < 0 || cfg.Hour > 23 || cfg.Minute < 0 || cfg.Minute > 59 {
		return errors.New("scan time must be a valid hour and minute")
	}
	bin, err := m.clamBinary()
	if err != nil {
		return err
	}
	ctx, unlock, err := m.clamLock(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	oldTimer, err := m.owned(clamTimerFile)
	if err != nil {
		return err
	}
	oldUnit, err := m.owned(clamDailyFile)
	if err != nil {
		return err
	}
	previousCfg, err := m.clamConfig()
	if err != nil {
		return err
	}
	data, err := json.Marshal(cfg)
	if err != nil {
		return err
	}

	timer := managed + "[Unit]\nDescription=Daily Meow ClamAV scan\n" +
		fmt.Sprintf("[Timer]\nOnCalendar=*-*-* %02d:%02d:00\nPersistent=true\n", cfg.Hour, cfg.Minute) +
		"[Install]\nWantedBy=timers.target\n"
	unit := managed + "[Unit]\nDescription=Meow ClamAV scan of managed sites\n" +
		"[Service]\nType=exec\nRuntimeMaxSec=1h\n" +
		"ExecStart=" + strings.Join(clamWorkerCommand(bin, clamDaily, ""), " ") + "\n"
	apply := func(timer, unit string, active bool) error {
		if !active {
			if oldTimer != "" {
				if _, err := m.run(ctx, "systemctl", "disable", "--now", clamDailyTimer); err != nil {
					return err
				}
			}
			return errors.Join(m.remove(clamTimerFile), m.remove(clamDailyFile))
		}
		if err := m.write(clamDailyFile, []byte(unit), 0644); err != nil {
			return err
		}
		if err := m.write(clamTimerFile, []byte(timer), 0644); err != nil {
			return err
		}
		if _, err := m.run(ctx, "systemctl", "daemon-reload"); err != nil {
			return err
		}
		if _, err := m.run(ctx, "systemctl", "enable", clamDailyTimer); err != nil {
			return err
		}
		_, err := m.run(ctx, "systemctl", "restart", clamDailyTimer)
		return err
	}
	if err := apply(timer, unit, cfg.Daily); err != nil {
		if !previousCfg.Daily && cfg.Daily {
			_, _ = m.run(ctx, "systemctl", "disable", "--now", clamDailyTimer)
		}
		return errors.Join(err, apply(oldTimer, oldUnit, previousCfg.Daily && oldTimer != "" && oldUnit != ""))
	}
	if err := m.write(clamConfigPath, data, 0600); err != nil {
		if !previousCfg.Daily && cfg.Daily {
			_, _ = m.run(ctx, "systemctl", "disable", "--now", clamDailyTimer)
		}
		return errors.Join(err, apply(oldTimer, oldUnit, previousCfg.Daily && oldTimer != "" && oldUnit != ""))
	}
	return nil
}

func (m Manager) clamBinary() (string, error) {
	switch bin := m.bin(); bin {
	case "/usr/bin/meow", "/usr/local/bin/meow":
		return bin, nil
	default:
		return "", errors.New("ClamAV jobs require Meow at its system install path")
	}
}

func (m Manager) clamSite(domain string) (isolation.Entry, error) {
	if _, err := isolation.PathsFor(m.Root, domain); err != nil {
		return isolation.Entry{}, err
	}
	entry, found, err := isolation.RegistryAt(m.Root).Get(domain)
	if err != nil {
		return entry, err
	}
	if !found || entry.State != isolation.StateActive {
		return entry, errors.New("only active managed sites can be scanned")
	}
	return entry, nil
}

// ScanClamAV scans one active managed site or all active managed sites.
func (m Manager) ScanClamAV(ctx context.Context, domain string) error {
	return m.scanClamWithLock(ctx, domain, "")
}

func (m Manager) scanClamWithLock(ctx context.Context, domain, parent string) error {
	ctx, release, err := m.clamLock(ctx)
	if err != nil {
		return err
	}
	defer release()
	return m.scanClamAV(ctx, domain, parent)
}

func (m Manager) scanClamAV(ctx context.Context, domain, parent string) error {
	cfg, err := m.clamConfig()
	if err != nil {
		return err
	}
	var sites []isolation.Entry
	if domain != "" {
		site, err := m.clamSite(domain)
		if err != nil {
			return err
		}
		sites = []isolation.Entry{site}
	} else {
		sites, err = isolation.RegistryAt(m.Root).List()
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
		report := m.scanClamSite(ctx, site, cfg, parent)
		if err := m.saveClamReport(report); err != nil {
			return err
		}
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

func (m Manager) scanClamSite(ctx context.Context, site isolation.Entry, cfg ClamAVConfig, parent string) ClamAVReport {
	report := ClamAVReport{Domain: site.Domain, At: time.Now().UTC(), Status: "error", Findings: []string{}}
	path, err := isolation.PathsFor(m.Root, site.Domain)
	if err != nil || site.UID < 1 || site.GID < 1 {
		report.Error = "The site has no valid isolation identity."
		return report
	}
	// Serialize with site deletion or account replacement, then verify the
	// UID and code tree again before running the scanner as that user.
	ctx, release, err := isolation.LockLifecycleWithin(ctx, m.Root, site.Domain, time.Second)
	if err != nil {
		report.Error = "The site is changing or its lifecycle lock is unavailable."
		return report
	}
	defer release()
	revalidated, found, err := isolation.RegistryAt(m.Root).Get(site.Domain)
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
	for _, provider := range m.clamFeeds(cfg, report.At) {
		if ctx.Err() != nil {
			failed = true
			break
		}
		if !provider.Enabled {
			continue
		}
		var extra string
		if provider.ID != "talos" {
			extra = m.path(clamStateDir + "/feeds/" + provider.ID + "/current")
			if st, err := os.Stat(extra); err != nil || !st.IsDir() {
				failed = true
				continue
			}
		}
		stale = stale || provider.Status == "stale"
		result := m.runClamScan(ctx, site, path.Code, provider.ID, extra, parent)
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

func (m Manager) clamReports(now time.Time) ([]ClamAVReport, error) {
	reports := []ClamAVReport{}
	b, err := os.ReadFile(m.path(clamStateDir + "/reports.json"))
	if errors.Is(err, os.ErrNotExist) {
		return reports, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, &reports); err != nil {
		return nil, err
	}
	filtered := []ClamAVReport{}
	for _, report := range reports {
		if now.Sub(report.At) <= 30*24*time.Hour {
			filtered = append(filtered, report)
		}
	}
	return filtered, nil
}

func (m Manager) saveClamReport(report ClamAVReport) error {
	reports, err := m.clamReports(report.At)
	if err != nil {
		return err
	}
	reports = append([]ClamAVReport{report}, reports...)
	if len(reports) > 100 {
		reports = reports[:100]
	}
	b, err := json.Marshal(reports)
	if err != nil {
		return err
	}
	return m.write(clamStateDir+"/reports.json", b, 0600)
}
