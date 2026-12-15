package update

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"meow/internal/core/hostunit"
	"meow/internal/core/sys"
)

type releaseHTTPFunc func(*http.Request) (*http.Response, error)

func (f releaseHTTPFunc) Do(req *http.Request) (*http.Response, error) { return f(req) }

func TestApprovedReleasePinsOfficialArchiveAndRecordsResult(t *testing.T) {
	const id = "0123456789abcdef"
	const version = "v1.2.3"
	const archiveURL = DefaultBaseURL + "/download/" + version + "/meowlemp-linux-amd64.tar.gz"
	archive, sum := buildTarGz(t, []tarEntry{
		{name: "meow", body: []byte("approved CLI")},
		{name: "meow-panel", body: []byte("approved panel")},
	})
	for _, tc := range []struct {
		name, state, workerSum, errorText string
		archive                           []byte
		requestCount                      int
	}{
		{"complete", "completed", sum, "", archive, 2},
		{"sidecar changed", "failed", strings.Repeat("a", 64), "checksum changed since approval", archive, 1},
		{"archive changed", "failed", sum, "checksum verification", []byte("different archive"), 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			var requests []string
			workerSum := sum
			client := releaseHTTPFunc(func(req *http.Request) (*http.Response, error) {
				url := req.URL.String()
				requests = append(requests, url)
				var body []byte
				switch url {
				case archiveURL + ".sha256":
					body = []byte(workerSum + "\n")
				case archiveURL:
					body = tc.archive
				default:
					return nil, errors.New("unexpected release source " + url)
				}
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(body)), Request: req}, nil
			})
			approval, err := CheckReleaseApproval(t.Context(), client, version, "amd64")
			if err != nil || approval != (ReleaseApproval{Version: version, SHA256: sum}) {
				t.Fatalf("preview approval = %+v, %v", approval, err)
			}
			store := ReleaseAttempts{Root: root}
			if err := store.Begin(id, approval); err != nil {
				t.Fatal(err)
			}
			out, _, _ := newTestUI()
			u := Updater{
				HTTP: client, UI: out, Arch: "amd64", CurrentVersion: "v1.1.0",
				Root: root, BinDir: filepath.Join(root, "bin"),
				BaseURL: "https://example.invalid/mirror", Ref: "latest", Edition: EditionCLI, File: "local.tar.gz",
			}
			requests, workerSum = nil, tc.workerSum
			err = u.RunPanelUpdate(t.Context(), id)
			if (tc.errorText == "" && err != nil) || (tc.errorText != "" && (err == nil || !strings.Contains(err.Error(), tc.errorText))) {
				t.Fatalf("worker result = %v, expected %q", err, tc.errorText)
			}
			if expected := []string{archiveURL + ".sha256", archiveURL}[:tc.requestCount]; !slices.Equal(requests, expected) {
				t.Fatalf("worker requests = %v, want %v", requests, expected)
			}
			result, err := (ReleaseAttempts{Root: root}).Read(id)
			if err != nil || result.ReleaseApproval != approval || result.State != tc.state {
				t.Fatalf("stored result = %+v, %v, want %s", result, err, tc.state)
			}
			panel, err := os.ReadFile(filepath.Join(u.BinDir, "meow-panel"))
			if tc.state == "completed" {
				if err != nil || string(panel) != "approved panel" {
					t.Fatalf("installed panel = %q, %v", panel, err)
				}
			} else if !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("failed update touched the installed panel: %q, %v", panel, err)
			}
		})
	}
}

func TestApprovedReleaseRejectsDifferentPendingArchive(t *testing.T) {
	root := t.TempDir()
	binDir := filepath.Join(root, "bin")
	checkpointDir := filepath.Join(binDir, pendingReleaseDir)
	if err := os.MkdirAll(checkpointDir, 0700); err != nil {
		t.Fatal(err)
	}
	stagedSum := strings.Repeat("b", 64)
	checkpoint := pendingRelease{
		Edition: EditionFull, Asset: "meowlemp-linux-amd64.tar.gz", SHA256: stagedSum,
		Binaries: map[string]string{"meow": stagedSum, "meow-panel": stagedSum},
	}
	if err := writeCheckpoint(checkpointDir, checkpoint); err != nil {
		t.Fatal(err)
	}
	const id = "0123456789abcdef"
	store := ReleaseAttempts{Root: root}
	if err := store.Begin(id, ReleaseApproval{Version: "v1.2.3", SHA256: strings.Repeat("a", 64)}); err != nil {
		t.Fatal(err)
	}
	out, _, _ := newTestUI()
	u := Updater{
		Root: root, BinDir: binDir, Arch: "amd64", CurrentVersion: "v1.0.0", UI: out,
		HTTP: releaseHTTPFunc(func(req *http.Request) (*http.Response, error) {
			t.Errorf("mismatched checkpoint triggered request for %s", req.URL)
			return nil, errors.New("unexpected HTTP request")
		}),
	}
	if err := u.RunPanelUpdate(t.Context(), id); err == nil || !strings.Contains(err.Error(), "another release is staged") {
		t.Fatalf("approved update with different checkpoint: %v", err)
	}
	attempt, err := store.Read(id)
	if err != nil || attempt.State != "failed" {
		t.Fatalf("attempt result = %+v, %v", attempt, err)
	}
}

type panelUpdateRunner func(context.Context, sys.Cmd) (sys.Result, error)

func (f panelUpdateRunner) Run(ctx context.Context, c sys.Cmd) (sys.Result, error) {
	return f(ctx, c)
}

func TestStartPanelUpdateAndStatus(t *testing.T) {
	approval := ReleaseApproval{Version: "v1.2.3", SHA256: strings.Repeat("a", 64)}

	t.Run("invalid approval", func(t *testing.T) {
		_, err := StartPanelUpdate(t.Context(), t.TempDir(), hostunit.Runner{}, ReleaseApproval{Version: "bad"})
		var pe *PanelUpdateError
		if !errors.As(err, &pe) || pe.Kind != PanelUpdateErrInvalid {
			t.Fatalf("got %v, want PanelUpdateErrInvalid", err)
		}
	})

	t.Run("busy when unit active", func(t *testing.T) {
		r := hostunit.Runner{Sys: panelUpdateRunner(func(_ context.Context, c sys.Cmd) (sys.Result, error) {
			return sys.Result{Stdout: []byte("meow-self-update-0123456789abcdef.service loaded active running\n")}, nil
		})}
		_, err := StartPanelUpdate(t.Context(), t.TempDir(), r, approval)
		var pe *PanelUpdateError
		if !errors.As(err, &pe) || pe.Kind != PanelUpdateErrBusy {
			t.Fatalf("got %v, want PanelUpdateErrBusy", err)
		}
	})

	t.Run("start failure cleans up running receipt", func(t *testing.T) {
		root := t.TempDir()
		r := hostunit.Runner{Sys: panelUpdateRunner(func(_ context.Context, c sys.Cmd) (sys.Result, error) {
			if c.Name == "systemd-run" {
				return sys.Result{Stderr: []byte("boom")}, errors.New("exit 1")
			}
			return sys.Result{}, nil
		})}
		_, err := StartPanelUpdate(t.Context(), root, r, approval)
		var pe *PanelUpdateError
		if !errors.As(err, &pe) || pe.Kind != PanelUpdateErrExec {
			t.Fatalf("got %v, want PanelUpdateErrExec", err)
		}
		entries, err := os.ReadDir(filepath.Join(root, releaseAttemptsDir))
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 0 {
			t.Fatalf("expected running receipt to be removed, found %d files", len(entries))
		}
	})

	t.Run("start timeout classifies as timeout and removes receipt", func(t *testing.T) {
		root := t.TempDir()
		ctx, cancel := context.WithCancel(t.Context())
		r := hostunit.Runner{Sys: panelUpdateRunner(func(_ context.Context, c sys.Cmd) (sys.Result, error) {
			if c.Name == "systemd-run" {
				cancel()
				return sys.Result{}, context.Canceled
			}
			return sys.Result{}, nil
		})}
		_, err := StartPanelUpdate(ctx, root, r, approval)
		var pe *PanelUpdateError
		if !errors.As(err, &pe) || pe.Kind != PanelUpdateErrTimeout {
			t.Fatalf("got %v, want PanelUpdateErrTimeout", err)
		}
		entries, err := os.ReadDir(filepath.Join(root, releaseAttemptsDir))
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 0 {
			t.Fatalf("expected running receipt to be removed on timeout, found %d files", len(entries))
		}
	})

	t.Run("status observes deactivating unit and not found", func(t *testing.T) {
		root := t.TempDir()
		var unitState string
		r := hostunit.Runner{Sys: panelUpdateRunner(func(_ context.Context, c sys.Cmd) (sys.Result, error) {
			if c.Name == "systemctl" && len(c.Args) > 0 && c.Args[len(c.Args)-1] != SelfUpdateUnitPrefix+"*.service" {
				return sys.Result{Stdout: []byte(unitState)}, nil
			}
			return sys.Result{}, nil
		})}
		launch, err := StartPanelUpdate(t.Context(), root, r, approval)
		if err != nil {
			t.Fatalf("StartPanelUpdate: %v", err)
		}
		unitState = launch.Unit + " loaded deactivating stop\n"
		st, err := PanelUpdateStatus(t.Context(), root, r, launch.ID)
		if err != nil || st.State != "running" {
			t.Fatalf("deactivating status = %+v, %v", st, err)
		}
		unitState = ""
		st, err = PanelUpdateStatus(t.Context(), root, r, launch.ID)
		if err != nil || st.State != "interrupted" {
			t.Fatalf("interrupted status = %+v, %v", st, err)
		}

		_, err = PanelUpdateStatus(t.Context(), root, r, "bad-id")
		var pe *PanelUpdateError
		if !errors.As(err, &pe) || pe.Kind != PanelUpdateErrNotFound {
			t.Fatalf("got %v, want PanelUpdateErrNotFound", err)
		}
	})
}
