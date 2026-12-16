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
	"meow/internal/core/stack/site"
	"meow/internal/core/state"
)

type ClamAVScanArgs struct {
	Domain string `json:"domain" validate:"omitempty,domain"`
}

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
	ID    string     `json:"id,omitempty"`
}

func clamWorkerCommand(bin, kind, domain string) []string {
	command := []string{bin, "security", ClamAVWorkerCommand, kind}
	if domain != "" {
		command = append(command, domain)
	}
	return command
}

func (m Manager) StartClamAVInstall(ctx context.Context) (string, error) {
	return m.clam().startClamJob(ctx, clamInstall, "", 10*time.Minute)
}

func (m Manager) StartClamAVScan(ctx context.Context, domain string) (string, error) {
	return m.clam().startScan(ctx, domain)
}

func (c clamManager) startScan(ctx context.Context, domain string) (string, error) {
	if domain != "" {
		if len(domain) > 253 || !site.ValidDomain(domain) {
			return "", validationError("invalid domain")
		}
		if _, err := c.clamSite(domain); err != nil {
			return "", err
		}
	}
	return c.startClamJob(ctx, clamScan, domain, time.Hour)
}

func (m Manager) StartClamAVUpdate(ctx context.Context) (string, error) {
	return m.clam().startClamJob(ctx, clamUpdate, "", time.Hour)
}

func clamUnit(kind, id string) string {
	unit := clamUnitPrefix + kind
	if id != "" {
		unit += "-" + id
	}
	return unit + ".service"
}

// activeClamJob accepts the fixed unit names used by earlier releases too.
func activeClamJob(active []string, kind string) (id string, running bool) {
	for _, unit := range active {
		if unit == clamUnit(kind, "") {
			return "", true
		}
		if suffix, ok := strings.CutPrefix(unit, clamUnitPrefix+kind+"-"); ok {
			id, ok := strings.CutSuffix(suffix, ".service")
			if ok && hostunit.ValidRunID(id) {
				return id, true
			}
		}
	}
	return "", false
}

func (c clamManager) startClamJob(ctx context.Context, kind, domain string, runtime time.Duration) (string, error) {
	bin, err := c.meowBinary("ClamAV jobs require Meow at its system install path")
	if err != nil {
		return "", err
	}
	// Serialize admissions until systemd has started the unit. The worker
	// acquires its own execution lock, including when started by the timer.
	launch := hostlock.Spec{Path: hostlock.Path(c.Root, "clamav-launch"), Label: "ClamAV job admission", Rank: hostlock.RankSite - 2}
	ctx, releaseLaunch, err := hostlock.Acquire(ctx, launch, hostlock.Options{Wait: 3 * time.Second})
	if err != nil {
		return "", err
	}
	defer releaseLaunch()
	units := hostunit.Runner{Sys: c.Runner}
	active, err := units.ActiveUnits(ctx, clamUnitPrefix+"*.service")
	if err != nil {
		return "", fmt.Errorf("list ClamAV jobs: %w", err)
	}
	for _, other := range clamJobKinds {
		if _, running := activeClamJob(active, other); running {
			return "", fmt.Errorf("%w: ClamAV %s is already running", hostlock.ErrBusy, other)
		}
	}
	// Check work initiated directly through the CLI as well as service units.
	_, releaseWork, err := c.clamLock(ctx)
	if err != nil {
		return "", err
	}
	releaseWork()
	if kind != clamInstall {
		if _, err := c.run(ctx, "clamscan", "--version"); err != nil {
			return "", fmt.Errorf("check ClamAV installation: %w", err)
		}
	}
	id, err := c.prepareClamRun(kind, domain)
	if err != nil {
		return "", fmt.Errorf("prepare ClamAV job: %w", err)
	}
	command := append(clamWorkerCommand(bin, kind, domain), "--job-id", id)
	res, err := units.Start(ctx, hostunit.UnitSpec{
		Unit: strings.TrimSuffix(clamUnit(kind, id), ".service"), ServiceType: "exec", RuntimeMax: runtime,
		Command: command,
	})
	if err != nil {
		if detail := hostunit.CompactDiagnostic(string(res.Stderr)); detail != "" {
			return id, fmt.Errorf("start ClamAV %s job: %w: %s", kind, err, detail)
		}
		return id, fmt.Errorf("start ClamAV %s job: %w", kind, err)
	}
	return id, nil
}

func (c clamManager) clamJobs(ctx context.Context) ([]ClamAVJob, error) {
	pattern := clamUnitPrefix + "*.service"
	units := hostunit.Runner{Sys: c.Runner}
	active, err := units.ActiveUnits(ctx, pattern)
	if err != nil {
		return nil, err
	}
	jobs := make([]ClamAVJob, 0, len(clamJobKinds))
	for _, kind := range clamJobKinds {
		job, err := c.readClamJob(kind)
		if err != nil {
			return nil, err
		}
		id, running := activeClamJob(active, kind)
		if !running && job.State == clamJobRunning && job.ID == "" {
			// A worker can start between listing the units and reading the file.
			active, err = units.ActiveUnits(ctx, pattern)
			if err != nil {
				return nil, err
			}
			job, err = c.readClamJob(kind)
			if err != nil {
				return nil, err
			}
			id, running = activeClamJob(active, kind)
		}
		job, err = c.observeClamJob(ctx, job, id, running)
		if err != nil {
			return nil, err
		}
		if job.State != "" {
			jobs = append(jobs, job)
		}
	}
	return jobs, nil
}

func (c clamManager) observeClamJob(ctx context.Context, job ClamAVJob, activeID string, running bool) (ClamAVJob, error) {
	if running && activeID == "" {
		if job.State == clamJobRunning && job.ID == "" {
			return job, nil
		}
		return ClamAVJob{Kind: job.Kind, State: clamJobRunning}, nil
	}
	id := job.ID
	if running {
		id = activeID
	}
	if id != "" {
		run, err := c.observeClamRun(ctx, id)
		switch {
		case err == nil:
			if run.Kind != job.Kind {
				return ClamAVJob{}, fmt.Errorf("ClamAV job %s is %s, expected %s", id, run.Kind, job.Kind)
			}
			at := &run.StartedAt
			if run.FinishedAt != nil {
				at = run.FinishedAt
			}
			return ClamAVJob{Kind: job.Kind, ID: id, State: run.State, At: at}, nil
		case !errors.Is(err, os.ErrNotExist):
			return ClamAVJob{}, err
		}
		// Earlier versions could prune the transcript of the last job of a
		// kind. Preserve a recorded legacy outcome without a dead link.
		job.ID = ""
		if running {
			return ClamAVJob{Kind: job.Kind, State: clamJobRunning}, nil
		}
	}
	if job.State == clamJobRunning {
		job.State = "interrupted"
	}
	return job, nil
}

func (c clamManager) readClamJob(kind string) (ClamAVJob, error) {
	job := ClamAVJob{Kind: kind}
	data, err := os.ReadFile(c.path(clamStateDir + "/jobs/" + kind + ".json"))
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

func (c clamManager) writeClamJob(job ClamAVJob) error {
	data, err := json.Marshal(job)
	if err != nil {
		return err
	}
	return c.write(clamStateDir+"/jobs/"+job.Kind+".json", data, 0600)
}

func (c clamManager) saveClamJob(kind, status string) error {
	now := time.Now().UTC()
	return c.writeClamJob(ClamAVJob{Kind: kind, State: status, At: &now})
}

// RunClamAVJob runs the systemd worker and records its outcome before the
// unit is collected. The install callback supplies the CLI's distro and UI.
func (m Manager) RunClamAVJob(ctx context.Context, kind, domain string, install func() error) error {
	return m.clam().runJob(ctx, kind, domain, install)
}

func (c clamManager) runJob(ctx context.Context, kind, domain string, install func() error) error {
	if !slices.Contains(clamJobKinds, kind) || (domain != "" && kind != clamScan) || (kind == clamInstall && install == nil) {
		return errors.New("invalid ClamAV worker arguments")
	}
	if err := c.saveClamJob(kind, clamJobRunning); err != nil {
		return err
	}
	err := c.runClamWork(ctx, kind, domain, "", install)
	return errors.Join(err, ctx.Err(), c.saveClamJob(kind, clamRunState(ctx, err)))
}

func (c clamManager) runClamWork(ctx context.Context, kind, domain, id string, install func() error) error {
	switch kind {
	case clamInstall:
		return install()
	case clamUpdate:
		return c.updateWithLock(ctx)
	case clamScan:
		return c.scanClamWithLock(ctx, domain, clamUnit(clamScan, id), id)
	case clamDaily:
		return c.runClamDaily(ctx)
	}
	return errors.New("invalid ClamAV worker kind")
}

func (c clamManager) runClamDaily(ctx context.Context) error {
	ctx, release, err := c.clamLock(ctx)
	if err != nil {
		return err
	}
	defer release()
	// Continue to scan with the available signatures if an update fails.
	updateErr := c.updateClamAV(ctx)
	return errors.Join(updateErr, c.scanClamAV(ctx, "", clamDailyUnit+".service", ""))
}

type clamPackageInstaller interface {
	PkgInstall(context.Context, string, ...string) error
}

func (m Manager) InstallClamAV(ctx context.Context, pkg clamPackageInstaller, dryRun bool) error {
	return m.clam().install(ctx, pkg, dryRun)
}

func (c clamManager) install(ctx context.Context, pkg clamPackageInstaller, dryRun bool) error {
	install := func(ctx context.Context) error {
		clamProgress(ctx, "Installing ClamAV and FreshClam packages")
		return pkg.PkgInstall(ctx, "Installing ClamAV and FreshClam", "clamav", "clamav-freshclam")
	}
	if dryRun {
		return install(ctx)
	}
	ctx, releaseInstall, err := (state.Store{Root: c.Root}).LockInstall(ctx)
	if err != nil {
		return err
	}
	defer releaseInstall()
	ctx, releaseClam, err := c.clamLock(ctx)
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
	clamProgress(ctx, "ClamAV packages installed")
	// FreshClam keeps official definitions current between Meow jobs.
	for _, unit := range clamUpdaterUnits {
		out, err := c.run(ctx, "systemctl", "show", "-p", "LoadState", "--value", unit)
		if err != nil || strings.TrimSpace(out) != "loaded" {
			continue
		}
		clamProgress(ctx, "Enabling the FreshClam service")
		if _, err := c.run(ctx, "systemctl", "enable", "--now", unit); err != nil {
			return err
		}
		break
	}
	return c.updateClamAV(ctx)
}
