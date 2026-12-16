package hostsecurity

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"meow/internal/core/hostlock"
	"meow/internal/core/hostunit"
	"meow/internal/core/isolation"
	"meow/internal/core/state"
	"meow/internal/core/sys"
)

func TestClamAVReportDistinguishesDetectionsAndLimits(t *testing.T) {
	const summary = "\nScanned files: 2\nInfected files: 1\nTotal errors: 0\n"
	detected := summarizeClamScan("/site/eicar.txt: Eicar-Signature FOUND"+summary, "talos", 1, true, false)
	if detected.failed || detected.limited || !detected.detected ||
		!slices.Equal(detected.findings, []string{"talos: /site/eicar.txt: Eicar-Signature FOUND"}) {
		t.Fatalf("expected one attributed detection, got %+v", detected)
	}
	limit := summarizeClamScan("/site/large: Heuristics.Limits.Exceeded.MaxFileSize FOUND"+summary, "interserver", 1, true, false)
	if limit.failed || !limit.limited || limit.detected || len(limit.findings) != 0 {
		t.Fatalf("limit is not an infection, got %+v", limit)
	}
	incomplete := summarizeClamScan("Database read failed", "lmd", 2, true, false)
	if !incomplete.failed {
		t.Fatal("an incomplete scan was reported as clean")
	}
	withErrors := summarizeClamScan(strings.Replace(summary, "Total errors: 0", "Total errors: 2", 1), "lmd", 0, false, false)
	if !withErrors.failed {
		t.Fatal("a scan with unreadable files was reported as clean")
	}
}

func TestClamAVScanRunsUnderSiteIdentityWithNoFileActions(t *testing.T) {
	spec := clamScannerSpec(isolation.Entry{UID: 1051, GID: 1052}, "/meow/example.org/public_html",
		"/var/lib/lemp/clamav/feeds/lmd/current", "meow-clamav-scan.service")
	for _, want := range []string{"User=1051", "Group=1052", "PrivateNetwork=yes", "ProtectSystem=strict",
		"BindsTo=meow-clamav-scan.service", "After=meow-clamav-scan.service"} {
		if !slices.Contains(spec.Properties, want) {
			t.Errorf("missing scanner property %s", want)
		}
	}
	args := spec.Command
	for _, want := range []string{
		"--follow-dir-symlinks=0", "--follow-file-symlinks=0", "--cross-fs=no", "--bytecode-unsigned=no",
		"--database=/var/lib/lemp/clamav/feeds/lmd/current",
	} {
		if !slices.Contains(args, want) {
			t.Errorf("missing scanner constraint %s", want)
		}
	}
	if args[len(args)-1] != "/meow/example.org/public_html" {
		t.Fatalf("unexpected scan target %s", args[len(args)-1])
	}
	for _, arg := range args {
		for _, prefix := range []string{"--move", "--copy", "--remove"} {
			if strings.HasPrefix(arg, prefix) {
				t.Errorf("unexpected file modification option %s", arg)
			}
		}
	}
}

type tarEntry struct {
	name     string
	contents string
	flag     byte
}

func clamTar(t *testing.T, entries ...tarEntry) []byte {
	t.Helper()
	var out bytes.Buffer
	compressed := gzip.NewWriter(&out)
	tw := tar.NewWriter(compressed)
	for _, entry := range entries {
		header := &tar.Header{Name: entry.name, Typeflag: entry.flag, Size: int64(len(entry.contents)), Mode: 0644}
		if header.Typeflag == tar.TypeSymlink {
			header.Linkname = "/etc/shadow"
		}
		if err := tw.WriteHeader(header); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(entry.contents)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := compressed.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func TestReadLMDSignaturesSelectsFixedRegularFiles(t *testing.T) {
	hash := tarEntry{"sigs/rfxn.hdb", "hash data", tar.TypeReg}
	hex := tarEntry{"sigs/rfxn.ndb", "hex data", tar.TypeReg}
	version := tarEntry{"sigs/maldet.sigs.ver", "202611270582\n", tar.TypeReg}
	unrelated := tarEntry{"../etc/unrelated.cbc", "not a loadable bytecode file", tar.TypeReg}
	entries, stamp, err := readLMDSignatures(clamTar(t, hash, hex, version, unrelated))
	if err != nil || len(entries) != 2 || string(entries["rfxn.ndb"]) != "hex data" ||
		stamp == nil || stamp.Format("2006-01-02") != "2026-11-27" {
		t.Fatalf("wrong files or source date: %v %v %v", entries, stamp, err)
	}
	symlink := tarEntry{"sigs/rfxn.hdb", "", tar.TypeSymlink}
	for _, bundle := range [][]byte{clamTar(t, symlink, hex), clamTar(t, hash), clamTar(t, hash, hash, hex)} {
		if _, _, err := readLMDSignatures(bundle); err == nil {
			t.Fatal("accepted missing, duplicate, or linked signature file")
		}
	}
}

type clamTestRunner func(context.Context, sys.Cmd) (sys.Result, error)

func (f clamTestRunner) Run(ctx context.Context, cmd sys.Cmd) (sys.Result, error) { return f(ctx, cmd) }

func TestClamAVAdmissionChecksAllUnitsAndReleasesWorkLockBeforeLaunch(t *testing.T) {
	ctx := context.Background()
	m := Manager{Root: t.TempDir(), Bin: "/usr/bin/meow"}
	var active string
	launched := false
	var launchedID string
	m.Runner = clamTestRunner(func(_ context.Context, cmd sys.Cmd) (sys.Result, error) {
		switch cmd.Name {
		case "systemctl":
			if !slices.Equal(cmd.Args, []string{"list-units", "--type=service", "--state=activating,active,deactivating", "--no-legend", "--plain", "meow-clamav-*.service"}) {
				t.Fatalf("unexpected unit query: %s", cmd.String())
			}
			return sys.Result{Stdout: []byte(active)}, nil
		case "systemd-run":
			launched = true
			launchedID = cmd.Args[len(cmd.Args)-1]
			want := []string{"--collect", "--quiet", "--service-type=exec", "--unit=meow-clamav-install-" + launchedID, "--property=RuntimeMaxSec=600000000us", "/usr/bin/meow", "security", ClamAVWorkerCommand, "install", "--job-id", launchedID}
			if !slices.Equal(cmd.Args, want) {
				t.Fatalf("unexpected worker: %s", cmd.String())
			}
			_, release, err := m.clam().clamLock(ctx)
			if err != nil {
				t.Fatalf("worker could not acquire independent lock: %v", err)
			}
			release()
			return sys.Result{}, nil
		default:
			t.Fatalf("unexpected command: %s", cmd.String())
			return sys.Result{}, nil
		}
	})
	for _, state := range []string{"activating", "deactivating"} {
		active = "meow-clamav-daily.service loaded " + state + " start Daily scan\n"
		if _, err := m.StartClamAVInstall(ctx); !errors.Is(err, hostlock.ErrBusy) || launched {
			t.Fatalf("install should be busy while scheduled scan is %s, launched %t, error %v", state, launched, err)
		}
	}
	active = ""
	if id, err := m.StartClamAVInstall(ctx); err != nil || !launched || id != launchedID || !hostunit.ValidRunID(id) {
		t.Fatalf("install should launch without clamscan, launched %t, ID %s, error %v", launched, id, err)
	}
}

func TestClamAVStatusObservesActiveAndCollectedJobs(t *testing.T) {
	ctx := context.Background()
	active := "meow-clamav-daily.service loaded activating start Daily scan\n"
	m := Manager{Root: t.TempDir(), Runner: clamTestRunner(func(_ context.Context, cmd sys.Cmd) (sys.Result, error) {
		switch cmd.Name {
		case "clamscan":
			return sys.Result{Stdout: []byte("ClamAV 1.4.3\n")}, nil
		case "systemctl":
			return sys.Result{Stdout: []byte(active)}, nil
		default:
			t.Fatalf("unexpected command: %s", cmd.String())
			return sys.Result{}, nil
		}
	})}
	if err := m.RunClamAVJob(ctx, clamInstall, "", func() error { return errors.New("failed install") }); err == nil {
		t.Fatal("failed worker returned success")
	}
	if err := m.clam().writeClamJob(ClamAVJob{Kind: clamUpdate, State: "completed", ID: "0123456789abcdef"}); err != nil {
		t.Fatal(err)
	}
	if err := m.clam().saveClamJob(clamScan, clamJobRunning); err != nil {
		t.Fatal(err)
	}
	status, err := m.ClamAV(ctx)
	if err != nil || !status.Installed || !status.ScanRunning || status.InstallRunning || status.UpdateRunning {
		t.Fatalf("unexpected live status: %+v, %v", status, err)
	}
	if len(status.Jobs) != 4 {
		t.Fatalf("unexpected jobs: %+v", status.Jobs)
	}
	for i, want := range []string{"failed", "completed", "interrupted", "running"} {
		if got := status.Jobs[i]; got.Kind != clamJobKinds[i] || got.State != want || got.ID != "" {
			t.Errorf("job %d = %+v, want %s %s", i, got, clamJobKinds[i], want)
		}
	}
}

func TestClamAVConsoleReadsLiveOutputAndKeepsSeparateRetries(t *testing.T) {
	var active string
	m := Manager{Root: t.TempDir(), Runner: clamTestRunner(func(_ context.Context, cmd sys.Cmd) (sys.Result, error) {
		if cmd.Name == "clamscan" {
			return sys.Result{Stdout: []byte("ClamAV 1.4.3\n")}, nil
		}
		if cmd.Name != "systemctl" || len(cmd.Args) == 0 || cmd.Args[0] != "list-units" {
			t.Fatalf("unexpected command: %s", cmd.String())
		}
		if !slices.Contains(cmd.Args, "--state=activating,active,deactivating") {
			return sys.Result{}, nil
		}
		return sys.Result{Stdout: []byte(active)}, nil
	})}
	ctx := t.Context()
	checkSummary := func(id, state string) {
		t.Helper()
		status, err := m.ClamAV(ctx)
		if err != nil || len(status.Jobs) != 1 {
			t.Fatalf("job list: %+v, %v", status.Jobs, err)
		}
		if job := status.Jobs[0]; job.ID != id || job.State != state || status.InstallRunning != (state == "running") {
			t.Fatalf("job list contains %+v, want %s %s (running flag %t)", job, id, state, status.InstallRunning)
		}
	}
	id, err := m.clam().prepareClamRun(clamInstall, "")
	if err != nil {
		t.Fatal(err)
	}
	active = clamUnit(clamInstall, id) + " loaded deactivating stop\n"
	installErr := errors.New("package install failed")
	var offset int64
	if err := m.RunClamAVConsoleJob(ctx, id, clamInstall, "", func(ctx context.Context) error {
		fmt.Fprintln(ClamAVConsoleOutput(ctx), "Fetching https://user:password@example.org/packages")
		status, err := m.ClamAVConsoleJob(ctx, id, 0)
		if err != nil || status.State != "running" || status.Output != "Fetching https://***@example.org/packages\n" {
			t.Fatalf("live job: %+v, %v", status, err)
		}
		checkSummary(id, status.State)
		offset = status.NextOffset
		return installErr
	}); !errors.Is(err, installErr) {
		t.Fatalf("worker error: %v", err)
	}
	checkSummary(id, "failed")
	active = ""
	checkSummary(id, "failed")
	retry, err := m.clam().prepareClamRun(clamInstall, "")
	if err != nil || id == retry {
		t.Fatalf("retry job %q, %v", retry, err)
	}
	active = clamUnit(clamInstall, retry) + " loaded active running\n"
	status, err := m.ClamAVConsoleJob(ctx, id, offset)
	if err != nil || status.State != "failed" || status.Output != "ClamAV job failed\n" || status.FinishedAt == nil {
		t.Fatalf("finished job: %+v, %v", status, err)
	}
	status, err = m.ClamAVConsoleJob(ctx, retry, 0)
	if err != nil || status.State != "running" || status.Output != "" {
		t.Fatalf("retry run: %+v, %v", status, err)
	}
	checkSummary(retry, status.State)
	// Simulate a worker that published its latest-job reference and then
	// exited without writing its terminal outcome.
	if err := m.clam().writeClamJob(ClamAVJob{Kind: clamInstall, ID: retry}); err != nil {
		t.Fatal(err)
	}
	active = ""
	status, err = m.ClamAVConsoleJob(ctx, retry, 0)
	if err != nil || status.State != "interrupted" || status.FinishedAt == nil {
		t.Fatalf("interrupted run: %+v, %v", status, err)
	}
	checkSummary(retry, status.State)
}

func TestClamAVConsoleRetainsLatestJobOfEachKind(t *testing.T) {
	m := Manager{Root: t.TempDir()}
	id, err := m.clam().prepareClamRun(clamInstall, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := m.RunClamAVConsoleJob(t.Context(), id, clamInstall, "", func(ctx context.Context) error {
		fmt.Fprintln(ClamAVConsoleOutput(ctx), "installation transcript")
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(m.ops().path(clamRunFile(id)), old, old); err != nil {
		t.Fatal(err)
	}
	for range clamRunLimit + 1 {
		if _, err := m.clam().prepareClamRun(clamUpdate, ""); err != nil {
			t.Fatal(err)
		}
	}
	job, err := m.ClamAVConsoleJob(t.Context(), id, 0)
	if err != nil || job.State != "completed" || !strings.Contains(job.Output, "installation transcript") {
		t.Fatalf("last installation: %+v, %v", job, err)
	}
	entries, err := os.ReadDir(m.ops().path(clamRunsDir))
	if err != nil {
		t.Fatal(err)
	}
	var records int
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".json") {
			records++
		}
	}
	if records != clamRunLimit {
		t.Fatalf("retained %d job records, want %d", records, clamRunLimit)
	}
}

func TestClamAVConsoleBoundsOutput(t *testing.T) {
	m := Manager{Root: t.TempDir()}
	id, err := m.clam().prepareClamRun(clamInstall, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := m.RunClamAVConsoleJob(t.Context(), id, clamInstall, "", func(ctx context.Context) error {
		out := ClamAVConsoleOutput(ctx)
		line := strings.Repeat("a", 4096)
		for range 100 {
			fmt.Fprintln(out, line)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	status, err := m.ClamAVConsoleJob(t.Context(), id, 0)
	if err != nil || status.State != "completed" || !status.Truncated || len(status.Output) > clamOutputCap {
		t.Fatalf("job state %s, truncated %t, output length %d, error %v",
			status.State, status.Truncated, len(status.Output), err)
	}
}

func TestClamAVDailyScansAfterUpdateFailure(t *testing.T) {
	ctx := context.Background()
	const domain = "example.org"
	var scanned bool
	updateErr := errors.New("download failed")
	m := Manager{Root: t.TempDir(), Runner: clamTestRunner(func(_ context.Context, cmd sys.Cmd) (sys.Result, error) {
		switch cmd.Name {
		case "systemctl":
			return sys.Result{}, nil
		case "freshclam":
			return sys.Result{}, updateErr
		case "systemd-run":
			scanned = true
			if !slices.Contains(cmd.Args, "--property=BindsTo=meow-clamav-daily.service") ||
				!slices.Contains(cmd.Args, "--property=User=1051") {
				t.Fatalf("unexpected daily scanner command: %s", cmd.String())
			}
			return sys.Result{Stdout: []byte("Scanned files: 2\nInfected files: 0\nTotal errors: 0\n")}, nil
		default:
			t.Fatalf("unexpected command: %s", cmd.String())
			return sys.Result{}, nil
		}
	})}
	if err := isolation.RegistryAt(m.Root).Put(isolation.Entry{Domain: domain, ID: "0123abcd", User: "s_example", UID: 1051, GID: 1052, State: isolation.StateActive}); err != nil {
		t.Fatal(err)
	}
	paths, err := isolation.PathsFor(m.Root, domain)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(paths.Code, 0755); err != nil {
		t.Fatal(err)
	}
	if err := m.ConfigureClamAV(ctx, ClamAVConfig{Daily: true, Hour: 3}); err != nil {
		t.Fatal(err)
	}
	unit, err := m.ops().owned(clamDailyFile)
	if err != nil || !strings.Contains(unit, "Type=exec\nRuntimeMaxSec=1h\nExecStart=/usr/local/bin/meow security clam-job daily\n") {
		t.Fatalf("unexpected daily unit: %s (%v)", unit, err)
	}
	if err := m.RunClamAVJob(ctx, clamDaily, "", nil); !errors.Is(err, updateErr) || !scanned {
		t.Fatalf("daily worker should record update failure and scan anyway: scanned %t, error %v", scanned, err)
	}
	reports, err := m.clam().clamReports(time.Now())
	if err != nil || len(reports) != 1 || reports[0].Status != "clean" {
		t.Fatalf("daily scan reports: %+v, %v", reports, err)
	}
	job, err := m.clam().readClamJob(clamDaily)
	if err != nil || job.State != "failed" {
		t.Fatalf("daily job: %+v, %v", job, err)
	}
}

func TestClamAVScanConsoleKeepsReportsForItsOwnRun(t *testing.T) {
	ctx := t.Context()
	m := Manager{Root: t.TempDir(), Bin: "/usr/local/bin/meow"}
	domains := []string{"clean.example.org", "detected.example.org"}
	for i, domain := range domains {
		site := isolation.Entry{ID: fmt.Sprintf("%08x", i+1), Domain: domain, User: fmt.Sprintf("s_%d", i), UID: 1051 + i, GID: 1051 + i, State: isolation.StateActive}
		if err := isolation.RegistryAt(m.Root).Put(site); err != nil {
			t.Fatal(err)
		}
		paths, err := isolation.PathsFor(m.Root, domain)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(paths.Code, 0755); err != nil {
			t.Fatal(err)
		}
	}

	var launchedID string
	m.Runner = clamTestRunner(func(_ context.Context, cmd sys.Cmd) (sys.Result, error) {
		switch cmd.Name {
		case "systemctl", "clamscan":
			return sys.Result{}, nil
		case "systemd-run":
			if slices.Contains(cmd.Args, "--job-id") {
				launchedID = cmd.Args[len(cmd.Args)-1]
				return sys.Result{}, nil
			}
			if !slices.Contains(cmd.Args, "--property=BindsTo="+clamUnit(clamScan, launchedID)) {
				t.Fatalf("scanner did not follow its own scan job: %s", cmd.String())
			}
			if strings.Contains(cmd.Args[len(cmd.Args)-1], domains[1]) {
				return sys.Result{Stdout: []byte("sample.txt: Example.Test FOUND\nScanned files: 1\nInfected files: 1\nTotal errors: 0\n"), ExitCode: 1}, nil
			}
			return sys.Result{Stdout: []byte("Scanned files: 1\nInfected files: 0\nTotal errors: 0\n")}, nil
		default:
			t.Fatalf("unexpected command: %s", cmd.String())
			return sys.Result{}, nil
		}
	})

	for _, selected := range []string{"", domains[0]} {
		id, err := m.StartClamAVScan(ctx, selected)
		if err != nil || id != launchedID || id == "" {
			t.Fatalf("start scan: %q, %v", id, err)
		}
		if err := m.RunClamAVConsoleJob(ctx, id, clamScan, selected, nil); err != nil {
			t.Fatal(err)
		}
		job, err := m.ClamAVConsoleJob(ctx, id, 0)
		if err != nil || job.State != "completed" || job.Domain != selected || !strings.Contains(job.Output, "Scanning "+domains[0]) {
			t.Fatalf("scan console: %+v, %v", job, err)
		}
		got := make(map[string]string)
		for _, report := range job.Reports {
			if report.Job != id || (report.Status == "detected" && report.FindingCount != 1) {
				t.Fatalf("unexpected report: %+v", report)
			}
			if report.Status == "detected" {
				page, err := m.ClamAVReportFindings(report.ID, 0)
				if err != nil || len(page.Findings) != 1 || !strings.Contains(page.Findings[0], "Example.Test") || page.NextOffset != nil {
					t.Fatalf("scan findings: %+v, %v", page, err)
				}
			}
			got[report.Domain] = report.Status
		}
		if got[domains[0]] != "clean" || (selected == "" && got[domains[1]] != "detected") || (selected != "" && len(job.Reports) != 1) {
			t.Fatalf("wrong reports for selection %q: %+v", selected, job.Reports)
		}
	}
}

func TestClamAVScanCancellationStopsChildBeforeUnlockingSite(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	const domain = "example.org"
	m := Manager{Root: t.TempDir()}
	if err := isolation.RegistryAt(m.Root).Put(isolation.Entry{Domain: domain, ID: "0123abcd", User: "s_example", UID: 1051, GID: 1052, State: isolation.StateActive}); err != nil {
		t.Fatal(err)
	}
	paths, err := isolation.PathsFor(m.Root, domain)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(paths.Code, 0755); err != nil {
		t.Fatal(err)
	}
	var child string
	var stopped bool
	m.Runner = clamTestRunner(func(runCtx context.Context, cmd sys.Cmd) (sys.Result, error) {
		switch cmd.Name {
		case "systemd-run":
			for _, arg := range cmd.Args {
				if unit, ok := strings.CutPrefix(arg, "--unit="); ok {
					child = unit
				}
			}
			cancel()
			return sys.Result{}, runCtx.Err()
		case "systemctl":
			stopped = true
			if child == "" || !slices.Equal(cmd.Args, []string{"stop", child}) || runCtx.Err() != nil {
				t.Fatalf("unexpected cleanup: %s (%v)", cmd.String(), runCtx.Err())
			}
			_, release, err := isolation.LockLifecycleWithin(context.Background(), m.Root, domain, 0)
			if err == nil {
				release()
			}
			if !errors.Is(err, hostlock.ErrBusy) {
				t.Fatalf("site lock must be held during child cleanup: %v", err)
			}
			return sys.Result{}, nil
		default:
			t.Fatalf("unexpected command: %s", cmd.String())
			return sys.Result{}, nil
		}
	})
	if err := m.ScanClamAV(ctx, domain); !errors.Is(err, context.Canceled) || !stopped {
		t.Fatalf("scan cancellation lost: stopped %t, error %v", stopped, err)
	}
}

type testClamInstaller func(context.Context, string, ...string) error

func (f testClamInstaller) PkgInstall(ctx context.Context, desc string, names ...string) error {
	return f(ctx, desc, names...)
}

func TestClamAVPackageInstallTakesInstallLockOutsideConfig(t *testing.T) {
	ctx := context.Background()
	m := Manager{Root: t.TempDir()}
	store := state.Store{Root: m.Root}
	called := false
	packageError := errors.New("package install failed")
	installer := testClamInstaller(func(installCtx context.Context, _ string, names ...string) error {
		called = true
		if !hostlock.Held(installCtx, filepath.Dir(store.File())) || hostlock.Held(installCtx, hostlock.Config(m.Root).Path) ||
			!slices.Equal(names, []string{"clamav", "clamav-freshclam"}) {
			t.Fatalf("unexpected lock or packages: %v", names)
		}
		return packageError
	})
	_, release, err := store.LockInstall(ctx)
	if err != nil {
		t.Fatal(err)
	}
	err = m.InstallClamAV(ctx, installer, false)
	release()
	if !errors.Is(err, hostlock.ErrBusy) || called {
		t.Fatalf("locked install ran package manager: %t, %v", called, err)
	}
	if err := m.InstallClamAV(ctx, installer, false); !errors.Is(err, packageError) || !called {
		t.Fatalf("unexpected package result: ran %t, error %v", called, err)
	}
}

func TestActivateClamFeedKeepsLastKnownGood(t *testing.T) {
	var reject bool
	m := Manager{Root: t.TempDir()}
	m.Runner = clamTestRunner(func(_ context.Context, cmd sys.Cmd) (sys.Result, error) {
		if cmd.Name != "systemd-run" || !slices.Contains(cmd.Args, "--uid=nobody") ||
			!slices.Contains(cmd.Args, "--bytecode-unsigned=no") {
			t.Fatalf("unexpected validation invocation: %s", cmd.String())
		}
		info, err := os.Stat(m.ops().path(clamStateDir))
		if err != nil || info.Mode().Perm() != 0711 {
			return sys.Result{}, fmt.Errorf("ClamAV state must be traversable by the validator: %v, %v", info, err)
		}
		if reject {
			return sys.Result{ExitCode: 2, Stderr: []byte("malformed signature at https://user:secret@example.test/db\n\x1b")}, errors.New("exit status 2")
		}
		return sys.Result{}, nil
	})
	if _, err := m.clam().prepareClamRun(clamUpdate, ""); err != nil {
		t.Fatal(err)
	}
	state, err := os.Stat(m.ops().path(clamStateDir))
	if err != nil || state.Mode().Perm() != 0711 {
		t.Errorf("initial ClamAV state mode: %v, %v", state, err)
	}
	if err := os.Chmod(m.ops().path(clamStateDir), 0700); err != nil {
		t.Fatal(err)
	}
	current := m.ops().path(clamStateDir + "/feeds/interserver/current/interserver256.hdb")
	for _, step := range []struct {
		name   string
		data   string
		reject bool
		active string
	}{
		{"first", "working version", false, "working version"},
		{"failure", "broken version", true, "working version"},
		{"replacement", "new version", false, "new version"},
	} {
		t.Run(step.name, func(t *testing.T) {
			reject = step.reject
			err := m.clam().activateClamFeed(context.Background(), "interserver", map[string][]byte{"interserver256.hdb": []byte(step.data)})
			if (err != nil) != step.reject {
				t.Fatalf("activate: %v", err)
			}
			if step.reject && (!strings.Contains(err.Error(), "exit status 2") ||
				!strings.Contains(err.Error(), "malformed signature") ||
				strings.ContainsAny(err.Error(), "\n\x1b") || strings.Contains(err.Error(), "secret")) {
				t.Fatalf("missing sanitized validation diagnostic: %v", err)
			}
			data, err := os.ReadFile(current)
			if err != nil || string(data) != step.active {
				t.Fatalf("last available generation = %q, error %v", data, err)
			}
			all, err := os.ReadDir(filepath.Dir(filepath.Dir(current)))
			if err != nil || len(all) != 2 {
				t.Fatalf("expected only current link and active generation, got %v %v", all, err)
			}
		})
	}
	runs, err := os.Stat(m.ops().path(clamRunsDir))
	if err != nil || runs.Mode().Perm() != 0700 {
		t.Fatalf("ClamAV console is private: %v, %v", runs, err)
	}
}

func TestClamAVScanRepairsLegacyFeedDirectory(t *testing.T) {
	const domain = "example.org"
	m := Manager{Root: t.TempDir()}
	if err := isolation.RegistryAt(m.Root).Put(isolation.Entry{
		Domain: domain, ID: "0123abcd", User: "s_example", UID: 1051, GID: 1052, State: isolation.StateActive,
	}); err != nil {
		t.Fatal(err)
	}
	paths, err := isolation.PathsFor(m.Root, domain)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(paths.Code, 0755); err != nil {
		t.Fatal(err)
	}
	if err := m.ops().write(clamConfigPath, []byte(`{"interserver":true,"lmd":true}`), 0600); err != nil {
		t.Fatal(err)
	}
	var databases []string
	for _, provider := range []string{"interserver", "lmd"} {
		current := m.ops().path(clamStateDir + "/feeds/" + provider + "/current")
		if err := os.MkdirAll(current, 0755); err != nil {
			t.Fatal(err)
		}
		databases = append(databases, "--database="+current)
	}
	if err := os.Chmod(m.ops().path(clamStateDir), 0700); err != nil {
		t.Fatal(err)
	}
	var scanned []string
	m.Runner = clamTestRunner(func(_ context.Context, cmd sys.Cmd) (sys.Result, error) {
		for _, database := range databases {
			if slices.Contains(cmd.Args, database) {
				state, err := os.Stat(m.ops().path(clamStateDir))
				if err != nil || state.Mode().Perm() != 0711 || !slices.Contains(cmd.Args, "--property=User=1051") {
					t.Fatalf("supplemental scanner cannot traverse its state: %v, %v, %s", state, err, cmd.String())
				}
				scanned = append(scanned, database)
			}
		}
		return sys.Result{Stdout: []byte("Scanned files: 1\nInfected files: 0\nTotal errors: 0\n")}, nil
	})
	if err := m.ScanClamAV(t.Context(), domain); err != nil || !slices.Equal(scanned, databases) {
		t.Fatalf("scanned %v, want %v, error %v", scanned, databases, err)
	}
}

func TestClamAVSourceStalenessAndReportRetention(t *testing.T) {
	now := time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)
	old := now.Add(-9 * 24 * time.Hour)
	f := showFeed("lmd", true, false, clamFeedState{Published: &old, Checked: now}, now)
	if f.Signed || f.Status != "stale" || f.CheckedAt == nil || !f.CheckedAt.Equal(now) {
		t.Fatalf("a fresh download made stale definitions appear fresh: %+v", f)
	}
	root := Manager{Root: t.TempDir()}
	if err := root.clam().saveClamReport(ClamAVReport{Domain: "old.example.org", At: now.Add(-31 * 24 * time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if err := root.clam().saveClamReport(ClamAVReport{Domain: "new.example.org", At: now}); err != nil {
		t.Fatal(err)
	}
	reports, err := root.clam().clamReports(now)
	if err != nil || len(reports) != 1 || reports[0].Domain != "new.example.org" {
		t.Fatalf("expected expired reports to be pruned, got %v, %v", reports, err)
	}
}

func TestClamAVReportHistoryAndFindingPages(t *testing.T) {
	m := Manager{Root: t.TempDir()}
	now := time.Now().UTC()
	findings := make([]string, 60)
	for index := range findings {
		findings[index] = fmt.Sprintf("finding-%d%s", index, strings.Repeat("<", 480))
	}
	legacy := ClamAVReport{Domain: "legacy.example.org", At: now, Status: "detected", Findings: findings}
	reports := []ClamAVReport{legacy}
	const job = "0123456789abcdef"
	for index := range clamReportLimit {
		reports = append(reports, ClamAVReport{
			Job: job, Domain: fmt.Sprintf("site-%d.example.org", index), At: now.Add(-time.Duration(index+1) * time.Minute),
			Status: "detected", Findings: findings,
		})
	}
	data, err := json.Marshal(reports)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.ops().write(clamReportFile, data, 0600); err != nil {
		t.Fatal(err)
	}
	history, err := m.clam().clamReportSummaries("")
	if err != nil || len(history) != clamReportLimit || history[0].Job != "" || history[0].FindingCount != len(findings) {
		t.Fatalf("history has %d entries, want %d including the legacy report, error %v", len(history), clamReportLimit, err)
	}
	byJob, err := m.clam().clamReportSummaries(job)
	if err != nil || len(byJob) != clamReportLimit-1 || byJob[0] != history[1] {
		t.Fatalf("job has %d entries, want %d from its retained reports, error %v", len(byJob), clamReportLimit-1, err)
	}
	summaryJSON, err := json.Marshal(history)
	if err != nil || len(summaryJSON) > 128<<10 || bytes.Contains(summaryJSON, []byte(`"findings"`)) {
		t.Fatalf("unexpected summary payload size %d, error %v", len(summaryJSON), err)
	}
	id := history[0].ID
	if err := m.clam().saveClamReport(ClamAVReport{Domain: "new.example.org", At: now.Add(time.Second)}); err != nil {
		t.Fatal(err)
	}
	var collected []string
	for offset := 0; ; {
		page, err := m.ClamAVReportFindings(id, offset)
		if err != nil || len(page.Findings) != clamFindingPageSize {
			t.Fatalf("offset %d yielded %d findings, error %v", offset, len(page.Findings), err)
		}
		collected = append(collected, page.Findings...)
		if page.NextOffset == nil {
			break
		}
		if *page.NextOffset != len(collected) || len(collected) >= len(findings) {
			t.Fatalf("next offset %d after %d findings", *page.NextOffset, len(collected))
		}
		offset = *page.NextOffset
	}
	if !slices.Equal(collected, findings) {
		t.Fatal("finding pages did not round-trip the legacy report")
	}
	if _, err := m.ClamAVReportFindings(history[len(history)-1].ID, 0); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("evicted report lookup returned %v", err)
	}
}

func TestClamAVMultipleDailyTimes(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	bin := filepath.Join(root, "usr", "local", "bin", "meow")
	if err := os.MkdirAll(filepath.Dir(bin), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"), 0755); err != nil {
		t.Fatal(err)
	}
	m := Manager{
		Root: root,
		Bin:  "/usr/local/bin/meow",
		Runner: sys.RunnerFunc(func(_ context.Context, cmd sys.Cmd) (sys.Result, error) {
			return sys.Result{Stdout: []byte("ClamAV 1.4.7\n")}, nil
		}),
	}
	cfg := ClamAVConfig{
		Daily: true,
		Times: []ClamAVScanTime{{Hour: 18, Minute: 30}, {Hour: 3, Minute: 0}, {Hour: 18, Minute: 30}},
	}
	if err := m.ConfigureClamAV(ctx, cfg); err != nil {
		t.Fatalf("ConfigureClamAV: %v", err)
	}
	timer, err := m.ops().owned(clamTimerFile)
	if err != nil {
		t.Fatal(err)
	}
	wantTimer := "OnCalendar=*-*-* 03:00:00\nOnCalendar=*-*-* 18:30:00\n"
	if !strings.Contains(timer, wantTimer) {
		t.Fatalf("timer = %q, want %q", timer, wantTimer)
	}
	loaded, err := m.clam().clamConfig()
	if err != nil {
		t.Fatal(err)
	}
	wantTimes := []ClamAVScanTime{{Hour: 3, Minute: 0}, {Hour: 18, Minute: 30}}
	if !slices.Equal(loaded.Times, wantTimes) || loaded.Hour != 3 || loaded.Minute != 0 {
		t.Fatalf("loaded config = %+v, want times %+v", loaded, wantTimes)
	}
}
