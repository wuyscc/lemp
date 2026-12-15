package hostsecurity

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"meow/internal/core/hostlock"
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
	active := "meow-clamav-daily.service loaded activating start Daily scan\n"
	launched := false
	m.Runner = clamTestRunner(func(_ context.Context, cmd sys.Cmd) (sys.Result, error) {
		switch cmd.Name {
		case "systemctl":
			if !slices.Equal(cmd.Args, []string{"list-units", "--type=service", "--state=activating,active", "--no-legend", "--plain", "meow-clamav-*.service"}) {
				t.Fatalf("unexpected unit query: %s", cmd.String())
			}
			return sys.Result{Stdout: []byte(active)}, nil
		case "systemd-run":
			launched = true
			want := []string{"--collect", "--quiet", "--service-type=exec", "--unit=meow-clamav-install", "--property=RuntimeMaxSec=600000000us", "/usr/bin/meow", "security", ClamAVWorkerCommand, "install"}
			if !slices.Equal(cmd.Args, want) {
				t.Fatalf("unexpected worker: %s", cmd.String())
			}
			_, release, err := m.clamLock(ctx)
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
	if err := m.StartClamAVInstall(ctx); !errors.Is(err, hostlock.ErrBusy) || launched {
		t.Fatalf("install should be busy during scheduled scan, launched %t, error %v", launched, err)
	}
	active = ""
	if err := m.StartClamAVInstall(ctx); err != nil || !launched {
		t.Fatalf("install should launch without clamscan, launched %t, error %v", launched, err)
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
	if err := m.saveClamJob(clamUpdate, "completed"); err != nil {
		t.Fatal(err)
	}
	if err := m.saveClamJob(clamScan, clamJobRunning); err != nil {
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
		if got := status.Jobs[i]; got.Kind != clamJobKinds[i] || got.State != want {
			t.Errorf("job %d = %+v, want %s %s", i, got, clamJobKinds[i], want)
		}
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
	unit, err := m.owned(clamDailyFile)
	if err != nil || !strings.Contains(unit, "Type=exec\nRuntimeMaxSec=1h\nExecStart=/usr/local/bin/meow security clam-job daily\n") {
		t.Fatalf("unexpected daily unit: %s (%v)", unit, err)
	}
	if err := m.RunClamAVJob(ctx, clamDaily, "", nil); !errors.Is(err, updateErr) || !scanned {
		t.Fatalf("daily worker should record update failure and scan anyway: scanned %t, error %v", scanned, err)
	}
	reports, err := m.clamReports(time.Now())
	if err != nil || len(reports) != 1 || reports[0].Status != "clean" {
		t.Fatalf("daily scan reports: %+v, %v", reports, err)
	}
	job, err := m.readClamJob(clamDaily)
	if err != nil || job.State != "failed" {
		t.Fatalf("daily job: %+v, %v", job, err)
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
	m := Manager{Root: t.TempDir(), Runner: clamTestRunner(func(_ context.Context, cmd sys.Cmd) (sys.Result, error) {
		if cmd.Name != "systemd-run" || !slices.Contains(cmd.Args, "--uid=nobody") ||
			!slices.Contains(cmd.Args, "--bytecode-unsigned=no") {
			t.Fatalf("unexpected validation invocation: %s", cmd.String())
		}
		if reject {
			return sys.Result{ExitCode: 2}, errors.New("malformed signature")
		}
		return sys.Result{}, nil
	})}
	current := m.path(clamStateDir + "/feeds/interserver/current/interserver256.hdb")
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
			err := m.activateClamFeed(context.Background(), "interserver", map[string][]byte{"interserver256.hdb": []byte(step.data)})
			if (err != nil) != step.reject {
				t.Fatalf("activate: %v", err)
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
}

func TestClamAVSourceStalenessAndReportRetention(t *testing.T) {
	now := time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)
	old := now.Add(-9 * 24 * time.Hour)
	f := showFeed("lmd", true, false, clamFeedState{Published: &old, Checked: now}, now)
	if f.Signed || f.Status != "stale" || f.CheckedAt == nil || !f.CheckedAt.Equal(now) {
		t.Fatalf("a fresh download made stale definitions appear fresh: %+v", f)
	}
	root := Manager{Root: t.TempDir()}
	if err := root.saveClamReport(ClamAVReport{Domain: "old.example.org", At: now.Add(-31 * 24 * time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if err := root.saveClamReport(ClamAVReport{Domain: "new.example.org", At: now}); err != nil {
		t.Fatal(err)
	}
	reports, err := root.clamReports(now)
	if err != nil || len(reports) != 1 || reports[0].Domain != "new.example.org" {
		t.Fatalf("expected expired reports to be pruned, got %v, %v", reports, err)
	}
}
