package hostsecurity

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"meow/internal/core/hostlock"
	"meow/internal/core/hostunit"
	"meow/internal/core/state"
)

const (
	// ClamAVWorkerCommand is the hidden CLI command used by the systemd units.
	ClamAVWorkerCommand = "clam-job"
	clamUnitPrefix      = "meow-clamav-"
	clamInstall         = "install"
	clamUpdate          = "update"
	clamScan            = "scan"
	clamDaily           = "daily"
	clamDailyUnit       = clamUnitPrefix + clamDaily
	clamJobRunning      = "running"
)

var clamJobKinds = []string{clamInstall, clamUpdate, clamScan, clamDaily}
var clamUpdaterUnits = []string{"clamav-freshclam.service", "freshclam.service"}

// ClamAVJob is the observed state of the most recent background job of a kind.
type ClamAVJob struct {
	Kind  string     `json:"kind"`
	State string     `json:"state"`
	At    *time.Time `json:"at,omitempty"`
}

func clamWorkerCommand(bin, kind, domain string) []string {
	command := []string{bin, "security", ClamAVWorkerCommand, kind}
	if domain != "" {
		command = append(command, domain)
	}
	return command
}

func (m Manager) StartClamAVInstall(ctx context.Context) error {
	return m.startClamJob(ctx, clamInstall, "", 10*time.Minute)
}

func (m Manager) StartClamAVScan(ctx context.Context, domain string) error {
	if domain != "" {
		if _, err := m.clamSite(domain); err != nil {
			return err
		}
	}
	return m.startClamJob(ctx, clamScan, domain, time.Hour)
}

func (m Manager) StartClamAVUpdate(ctx context.Context) error {
	return m.startClamJob(ctx, clamUpdate, "", time.Hour)
}

func (m Manager) startClamJob(ctx context.Context, kind, domain string, runtime time.Duration) error {
	bin, err := m.clamBinary()
	if err != nil {
		return err
	}
	// Serialize admissions until systemd has started the unit. The worker
	// acquires its own execution lock, including when started by the timer.
	launch := hostlock.Spec{Path: hostlock.Path(m.Root, "clamav-launch"), Label: "ClamAV job admission", Rank: hostlock.RankSite - 2}
	ctx, releaseLaunch, err := hostlock.Acquire(ctx, launch, hostlock.Options{Wait: 3 * time.Second})
	if err != nil {
		return err
	}
	defer releaseLaunch()
	units := hostunit.Runner{Sys: m.Runner}
	active, err := units.ActiveUnits(ctx, clamUnitPrefix+"*.service")
	if err != nil {
		return err
	}
	for _, other := range clamJobKinds {
		if slices.Contains(active, clamUnitPrefix+other+".service") {
			return fmt.Errorf("%w: ClamAV %s is already running", hostlock.ErrBusy, other)
		}
	}
	// Check work initiated directly through the CLI as well as service units.
	_, releaseWork, err := m.clamLock(ctx)
	if err != nil {
		return err
	}
	releaseWork()
	if kind != clamInstall {
		if _, err := m.run(ctx, "clamscan", "--version"); err != nil {
			return errors.New("install ClamAV before starting a job")
		}
	}
	_, err = units.Start(ctx, hostunit.UnitSpec{
		Unit: clamUnitPrefix + kind, ServiceType: "exec", RuntimeMax: runtime,
		Command: clamWorkerCommand(bin, kind, domain),
	})
	return err
}

func (m Manager) clamJobs(ctx context.Context) ([]ClamAVJob, error) {
	units := hostunit.Runner{Sys: m.Runner}
	pattern := clamUnitPrefix + "*.service"
	active, err := units.ActiveUnits(ctx, pattern)
	if err != nil {
		return nil, err
	}
	jobs := make([]ClamAVJob, 0, len(clamJobKinds))
	for _, kind := range clamJobKinds {
		job, err := m.readClamJob(kind)
		if err != nil {
			return nil, err
		}
		unit := clamUnitPrefix + kind + ".service"
		if slices.Contains(active, unit) {
			if job.State != clamJobRunning {
				job = ClamAVJob{Kind: kind, State: clamJobRunning}
			}
		} else if job.State == clamJobRunning {
			// A worker can start between listing the units and reading the file.
			active, err = units.ActiveUnits(ctx, pattern)
			if err != nil {
				return nil, err
			}
			job, err = m.readClamJob(kind)
			if err != nil {
				return nil, err
			}
			if job.State == clamJobRunning && !slices.Contains(active, unit) {
				job.State = "interrupted"
			}
		}
		if job.State != "" {
			jobs = append(jobs, job)
		}
	}
	return jobs, nil
}

func (m Manager) readClamJob(kind string) (ClamAVJob, error) {
	job := ClamAVJob{Kind: kind}
	data, err := os.ReadFile(m.path(clamStateDir + "/jobs/" + kind + ".json"))
	if errors.Is(err, os.ErrNotExist) {
		return job, nil
	}
	if err != nil {
		return job, err
	}
	if err := json.Unmarshal(data, &job); err != nil {
		return job, fmt.Errorf("read ClamAV %s job: %w", kind, err)
	}
	return job, nil
}

func (m Manager) saveClamJob(kind, status string) error {
	now := time.Now().UTC()
	data, err := json.Marshal(ClamAVJob{Kind: kind, State: status, At: &now})
	if err != nil {
		return err
	}
	return m.write(clamStateDir+"/jobs/"+kind+".json", data, 0600)
}

// RunClamAVJob runs the systemd worker and records its outcome before the
// unit is collected. The install callback supplies the CLI's distro and UI.
func (m Manager) RunClamAVJob(ctx context.Context, kind, domain string, install func() error) error {
	if !slices.Contains(clamJobKinds, kind) || (domain != "" && kind != clamScan) || (kind == clamInstall && install == nil) {
		return errors.New("invalid ClamAV worker arguments")
	}
	if err := m.saveClamJob(kind, clamJobRunning); err != nil {
		return err
	}
	var err error
	switch kind {
	case clamInstall:
		err = install()
	case clamUpdate:
		err = m.UpdateClamAV(ctx)
	case clamScan:
		err = m.scanClamWithLock(ctx, domain, clamUnitPrefix+clamScan+".service")
	case clamDaily:
		err = m.runClamDaily(ctx)
	}
	status := "completed"
	switch {
	case ctx.Err() != nil:
		status = "interrupted"
	case err != nil:
		status = "failed"
	}
	return errors.Join(err, ctx.Err(), m.saveClamJob(kind, status))
}

func (m Manager) runClamDaily(ctx context.Context) error {
	ctx, release, err := m.clamLock(ctx)
	if err != nil {
		return err
	}
	defer release()
	// Continue to scan with the available signatures if an update fails.
	updateErr := m.updateClamAV(ctx)
	return errors.Join(updateErr, m.scanClamAV(ctx, "", clamDailyUnit+".service"))
}

type clamPackageInstaller interface {
	PkgInstall(context.Context, string, ...string) error
}

func (m Manager) InstallClamAV(ctx context.Context, pkg clamPackageInstaller, dryRun bool) error {
	install := func(ctx context.Context) error {
		return pkg.PkgInstall(ctx, "Installing ClamAV and FreshClam", "clamav", "clamav-freshclam")
	}
	if dryRun {
		return install(ctx)
	}
	ctx, releaseInstall, err := (state.Store{Root: m.Root}).LockInstall(ctx)
	if err != nil {
		return err
	}
	defer releaseInstall()
	ctx, releaseClam, err := m.clamLock(ctx)
	if err != nil {
		return err
	}
	defer releaseClam()
	// Let apt or dnf handle signals without killing it mid-transaction.
	if err := install(context.WithoutCancel(ctx)); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	// FreshClam keeps official definitions current between Meow jobs.
	for _, unit := range clamUpdaterUnits {
		out, err := m.run(ctx, "systemctl", "show", "-p", "LoadState", "--value", unit)
		if err != nil || strings.TrimSpace(out) != "loaded" {
			continue
		}
		if _, err := m.run(ctx, "systemctl", "enable", "--now", unit); err != nil {
			return err
		}
		break
	}
	return m.updateClamAV(ctx)
}
