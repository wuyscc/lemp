package hostsecurity

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"meow/internal/core/hostunit"
	"meow/internal/core/sys"
)

const (
	interServerURL = "https://sigs.interserver.net/"
	lmdURL         = "https://cdn.rfxn.com/downloads/maldet-sigpack.tgz"
	maxFeedFile    = 16 << 20
	maxFeedArchive = 24 << 20
)

type clamFeedState struct {
	Published *time.Time `json:"published,omitempty"`
	Checked   time.Time  `json:"checked"`
	Error     string     `json:"error,omitempty"`
}

type clamFeedError struct {
	stage string
	cause error
}

func (e *clamFeedError) Error() string {
	return e.stage + ": " + hostunit.CompactDiagnostic(e.cause.Error())
}
func (e *clamFeedError) Unwrap() error { return e.cause }

func showFeed(id string, enabled, signed bool, state clamFeedState, now time.Time) ClamAVFeed {
	f := ClamAVFeed{ID: id, Enabled: enabled, Signed: signed, UpdatedAt: state.Published, Error: state.Error}
	if !state.Checked.IsZero() {
		f.CheckedAt = &state.Checked
	}
	switch {
	case !enabled:
		f.Status = "disabled"
	case state.Error != "":
		f.Status = "error"
	case state.Published == nil:
		f.Status = "missing"
	case now.Sub(*state.Published) > 7*24*time.Hour:
		f.Status = "stale"
	default:
		f.Status = "current"
	}
	return f
}

func (c clamManager) feedState(id string) clamFeedState {
	var s clamFeedState
	b, err := os.ReadFile(c.path(clamStateDir + "/feeds/" + id + "/status.json"))
	if err == nil {
		_ = json.Unmarshal(b, &s)
	}
	return s
}

func (c clamManager) talosPublished() *time.Time {
	var latest *time.Time
	for _, name := range []string{"daily.cld", "daily.cvd"} {
		info, err := os.Stat(c.path("/var/lib/clamav/" + name))
		if err != nil {
			continue
		}
		stamp := info.ModTime().UTC()
		if latest == nil || stamp.After(*latest) {
			latest = &stamp
		}
	}
	return latest
}

func (c clamManager) clamFeeds(cfg ClamAVConfig, now time.Time) []ClamAVFeed {
	talos := c.feedState("talos")
	if stamp := c.talosPublished(); stamp != nil && (talos.Published == nil || stamp.After(*talos.Published)) {
		talos.Published = stamp
	}
	return []ClamAVFeed{
		showFeed("talos", true, true, talos, now),
		showFeed("interserver", cfg.InterServer, false, c.feedState("interserver"), now),
		showFeed("lmd", cfg.LMD, false, c.feedState("lmd"), now),
	}
}

// UpdateClamAV refreshes the enabled providers. The packaged freshclam daemon
// owns official updates when active. A signal requests a check without opening
// a second downloader against the same database directory.
func (m Manager) UpdateClamAV(ctx context.Context) error {
	return m.clam().updateWithLock(ctx)
}

func (c clamManager) updateWithLock(ctx context.Context) error {
	ctx, release, err := c.clamLock(ctx)
	if err != nil {
		return err
	}
	defer release()
	return c.updateClamAV(ctx)
}

func (c clamManager) updateClamAV(ctx context.Context) error {
	cfg, err := c.clamConfig()
	if err != nil {
		return err
	}
	var failures []error
	record := func(id string, update func() (*time.Time, error)) {
		state := c.feedState(id)
		state.Checked = time.Now().UTC()
		clamProgress(ctx, "Refreshing signature source: "+id)
		stamp, err := update()
		if err != nil {
			var feedErr *clamFeedError
			if !errors.As(err, &feedErr) {
				feedErr = &clamFeedError{"FreshClam update check failed", err}
			}
			var available bool
			if id == "talos" {
				available = c.talosPublished() != nil
			} else {
				info, statErr := os.Stat(c.path(clamStateDir + "/feeds/" + id + "/current"))
				available = statErr == nil && info.IsDir()
			}
			state.Error = feedErr.stage + ". No prior signatures are available."
			if available {
				state.Error = feedErr.stage + ". Existing signatures were retained."
			}
			clamProgress(ctx, id+": "+state.Error)
			failures = append(failures, fmt.Errorf("%s: %w", id, feedErr))
		} else {
			if id != "talos" {
				clamProgress(ctx, "Signature refresh completed for "+id)
			}
			state.Error = ""
			state.Published = stamp
		}
		data, marshalErr := json.Marshal(state)
		if marshalErr != nil {
			failures = append(failures, marshalErr)
			return
		}
		if err := c.write(clamStateDir+"/feeds/"+id+"/status.json", data, 0644); err != nil {
			failures = append(failures, err)
		}
	}
	record("talos", func() (*time.Time, error) {
		for _, unit := range clamUpdaterUnits {
			if c.active(ctx, unit) {
				_, err := c.run(ctx, "systemctl", "kill", "--kill-whom=main", "--signal=SIGUSR1", unit)
				if err == nil {
					clamProgress(ctx, "Asked the FreshClam service to check for updates")
				}
				return nil, err
			}
		}
		_, err := c.run(ctx, "freshclam")
		if err == nil {
			clamProgress(ctx, "FreshClam update check completed")
		}
		return nil, err
	})
	if cfg.InterServer {
		record("interserver", func() (*time.Time, error) {
			hashes, modified, err := fetchClamFeed(ctx, interServerURL+"interserver256.hdb", maxFeedFile)
			if err != nil {
				return nil, &clamFeedError{"Could not download interserver256.hdb", err}
			}
			logical, _, err := fetchClamFeed(ctx, interServerURL+"shell.ldb", maxFeedFile)
			if err != nil {
				return nil, &clamFeedError{"Could not download shell.ldb", err}
			}
			// Keep allowlists, cleanup definitions, and executable bytecode
			// out of the scanner's supplemental database directory.
			return modified, c.activateClamFeed(ctx, "interserver", map[string][]byte{
				"interserver256.hdb": hashes, "shell.ldb": logical,
			})
		})
	}
	if cfg.LMD {
		record("lmd", func() (*time.Time, error) {
			archive, modified, err := fetchClamFeed(ctx, lmdURL, maxFeedArchive)
			if err != nil {
				return nil, &clamFeedError{"Could not download the LMD archive", err}
			}
			files, revision, err := readLMDSignatures(archive)
			if err != nil {
				return nil, &clamFeedError{"Could not read the LMD archive", err}
			}
			if revision != nil {
				modified = revision
			}
			return modified, c.activateClamFeed(ctx, "lmd", files)
		})
	}
	return errors.Join(failures...)
}

func fetchClamFeed(ctx context.Context, url string, max int64) ([]byte, *time.Time, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, nil, err
	}
	if req.URL.Scheme != "https" {
		return nil, nil, errors.New("signature feeds require HTTPS")
	}
	client := http.Client{
		Timeout: 90 * time.Second,
		CheckRedirect: func(next *http.Request, via []*http.Request) error {
			if len(via) >= 3 || next.URL.Scheme != "https" || next.URL.Host != req.URL.Host || next.URL.User != nil {
				return errors.New("signature feed redirected outside the HTTPS publisher endpoint")
			}
			return nil
		},
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, nil, fmt.Errorf("publisher returned HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, max+1))
	if err != nil {
		return nil, nil, err
	}
	if len(data) == 0 || int64(len(data)) > max {
		return nil, nil, errors.New("publisher returned an empty or oversized database")
	}
	var revision *time.Time
	if stamp, err := http.ParseTime(resp.Header.Get("Last-Modified")); err == nil {
		value := stamp.UTC()
		revision = &value
	}
	return data, revision, nil
}

// readLMDSignatures copies only the explicitly supported regular entries. No
// archive path, link, or metadata ever reaches a filesystem extraction tool.
func readLMDSignatures(raw []byte) (map[string][]byte, *time.Time, error) {
	bundle, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		return nil, nil, err
	}
	defer bundle.Close()
	const maxExpanded = 64 << 20
	bounded := &io.LimitedReader{R: bundle, N: maxExpanded + 1}
	archive := tar.NewReader(bounded)
	files := make(map[string][]byte, 2)
	var revision *time.Time
	for i := 0; i < 128; i++ {
		h, err := archive.Next()
		if errors.Is(err, io.EOF) && bounded.N > 0 {
			if len(files) != 2 {
				return nil, nil, errors.New("LMD archive did not contain both signature files")
			}
			// Read past the tar end marker to check the gzip trailer and
			// reject oversized data even if the named files were present.
			if _, err := io.Copy(io.Discard, bounded); err != nil || bounded.N == 0 {
				return nil, nil, errors.New("invalid or oversized LMD archive trailer")
			}
			return files, revision, nil
		}
		if err != nil {
			return nil, nil, fmt.Errorf("read LMD archive: %w", err)
		}
		switch h.Name {
		case "sigs/rfxn.hdb", "sigs/rfxn.ndb":
			base := filepath.Base(h.Name)
			if h.Typeflag != tar.TypeReg || h.Size <= 0 || h.Size > maxFeedFile || files[base] != nil {
				return nil, nil, fmt.Errorf("unexpected LMD archive entry: %s", base)
			}
			data, err := io.ReadAll(archive)
			if err != nil {
				return nil, nil, err
			}
			files[base] = data
		case "sigs/maldet.sigs.ver":
			if h.Typeflag != tar.TypeReg || h.Size < 8 || h.Size > 64 {
				return nil, nil, errors.New("invalid LMD revision entry")
			}
			data, err := io.ReadAll(archive)
			if err != nil {
				return nil, nil, err
			}
			if stamp, err := time.Parse("20060102", string(data[:8])); err == nil {
				revision = &stamp
			}
		}
	}
	return nil, nil, errors.New("LMD archive contains too many entries")
}

func (c clamManager) activateClamFeed(ctx context.Context, name string, files map[string][]byte) (err error) {
	if name != "interserver" && name != "lmd" {
		return errors.New("unknown supplemental ClamAV feed")
	}
	stage := "Could not stage the signature database"
	defer func() {
		if err != nil {
			err = &clamFeedError{stage, err}
		}
	}()
	if err := c.ensureClamStateDir(); err != nil {
		return err
	}
	root := c.path(clamStateDir + "/feeds/" + name)
	if err := os.MkdirAll(root, 0755); err != nil {
		return err
	}
	dir, err := os.MkdirTemp(root, "generation-")
	if err != nil {
		return err
	}
	activated := false
	defer func() {
		if !activated {
			_ = os.RemoveAll(dir)
		}
	}()
	for f, data := range files {
		switch f {
		case "interserver256.hdb", "shell.ldb", "rfxn.hdb", "rfxn.ndb":
		default:
			return errors.New("unsupported supplemental database format")
		}
		if err := sys.WriteFile(filepath.Join(dir, f), data, 0644); err != nil {
			return err
		}
	}
	if err := os.Chmod(dir, 0755); err != nil {
		return err
	}
	// Let the installed engine validate downloads as an unprivileged,
	// networkless worker. The current generation is untouched on failure.
	stage = "Could not validate the staged signature database"
	res, err := c.Runner.Run(ctx, sys.Cmd{Name: "systemd-run", Args: []string{
		"--quiet", "--pipe", "--wait", "--collect", "--uid=nobody", "--property=Type=exec",
		"--property=RuntimeMaxSec=2min", "--property=PrivateNetwork=yes", "--property=PrivateTmp=yes",
		"--property=ProtectSystem=strict", "--property=ProtectHome=yes", "--property=NoNewPrivileges=yes", "--property=MemoryMax=2G",
		"--", "/usr/bin/clamscan", "--bytecode-unsigned=no", "--database=" + dir, "--", "/etc/hostname",
	}, Stdout: io.Discard})
	if err != nil || res.ExitCode != 0 {
		diagnostic := hostunit.CompactDiagnostic(string(res.Stderr))
		if diagnostic == "" && err != nil {
			diagnostic = hostunit.CompactDiagnostic(err.Error())
		}
		return fmt.Errorf("validator exit status %d: %s", res.ExitCode, diagnostic)
	}
	stage = "Could not activate the signature database"
	current := filepath.Join(root, "current")
	link := filepath.Join(root, ".next-"+filepath.Base(dir))
	if err := os.Symlink(filepath.Base(dir), link); err != nil {
		return err
	}
	defer os.Remove(link)
	if err := os.Rename(link, current); err != nil {
		return err
	}
	activated = true
	entries, err := os.ReadDir(root)
	if err == nil {
		for _, entry := range entries {
			if entry.IsDir() && strings.HasPrefix(entry.Name(), "generation-") && entry.Name() != filepath.Base(dir) {
				_ = os.RemoveAll(filepath.Join(root, entry.Name()))
			}
		}
	}
	return nil
}
