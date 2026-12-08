//lint:file-ignore ST1005 error texts match the bash oracle (init/lib/update.sh)

// Package update implements self-update and binary verification against
// GitHub release tarballs and .sha256 checksums (port of init/lib/update.sh
// and init/lib/verify.sh).
package update

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"meow/internal/core/sys"
	"meow/internal/core/ui"
)

const (
	// DefaultBaseURL is the GitHub releases base URL for meow.
	DefaultBaseURL = "https://github.com/wuyscc/lemp/releases"

	// DefaultBinDir is the default directory containing installed binaries.
	DefaultBinDir = "/usr/local/bin"

	// EditionCLI installs only the meow binary.
	EditionCLI = "cli"
	// EditionFull installs both meow and meow-panel.
	EditionFull = "full"

	maxChecksumBytes = 4096
	maxBinaryBytes   = 256 << 20 // 256 MiB safety cap per extracted binary
)

// HTTPDoer performs HTTP requests (for example *http.Client).
type HTTPDoer interface {
	Do(*http.Request) (*http.Response, error)
}

var githubReleaseTagRe = regexp.MustCompile(`/releases/download/([^/]+)(?:/|$)`)
var releaseTagRe = regexp.MustCompile(`/releases/([^/]+)/downloads(?:/|$)`)

// ReleaseURL returns the release download base URL. If baseURL is non-empty
// (for example MEOW_BASE_URL), it is returned with any trailing slash removed.
// Otherwise, if ref is empty or "latest", the latest release download URL is
// returned; else the tagged release downloads URL is returned.
func ReleaseURL(baseURL, ref string) string {
	if baseURL != "" {
		return strings.TrimRight(baseURL, "/")
	}
	ref = strings.Trim(strings.TrimSpace(ref), "/")
	if ref == "" || ref == "latest" {
		return DefaultBaseURL + "/latest/download"
	}
	return DefaultBaseURL + "/download/" + ref
}

// AssetName returns the release tarball filename for edition ("cli" or "full")
// and architecture (amd64/x86_64 or arm64/aarch64).
func AssetName(edition, arch string) (string, error) {
	normArch, err := normalizeArch(arch)
	if err != nil {
		return "", err
	}
	switch edition {
	case EditionCLI:
		return "meowlemp-cli-linux-" + normArch + ".tar.gz", nil
	case EditionFull:
		return "meowlemp-linux-" + normArch + ".tar.gz", nil
	default:
		return "", fmt.Errorf("unknown edition: %s (use cli or full)", edition)
	}
}

// DetectEdition returns EditionFull if <binDir>/meow-panel exists as a
// non-directory file, otherwise EditionCLI.
func DetectEdition(binDir string) string {
	info, err := os.Stat(filepath.Join(resolveBinDir(binDir), "meow-panel"))
	if err == nil && !info.IsDir() {
		return EditionFull
	}
	return EditionCLI
}

func normalizeArch(arch string) (string, error) {
	switch arch {
	case "amd64", "x86_64":
		return "amd64", nil
	case "arm64", "aarch64":
		return "arm64", nil
	default:
		return "", fmt.Errorf("unsupported architecture: %s", arch)
	}
}

func resolveBinDir(binDir string) string {
	if binDir != "" {
		return binDir
	}
	return DefaultBinDir
}

func editionBinaries(edition string) []string {
	if edition == EditionFull {
		return []string{"meow", "meow-panel"}
	}
	return []string{"meow"}
}

// CheckResult describes the outcome of Updater.Check.
type CheckResult struct {
	Edition         string
	Arch            string
	Asset           string
	ReleaseURL      string // download base for the checked release
	RemoteSHA256    string
	LocalSHA256     string
	RemoteVersion   string
	CurrentVersion  string
	UpdateAvailable bool
}

// Updater checks for and installs release updates into BinDir.
type Updater struct {
	HTTP           HTTPDoer
	UI             *ui.UI
	Prompter       *ui.Prompter
	BaseURL        string
	Ref            string
	Arch           string
	Edition        string
	BinDir         string // default /usr/local/bin
	CurrentVersion string
	DryRun         bool
	LocalSHA256    string // optional expected sha256 of the currently installed release tarball
	ChecksumPath   string // optional path to read/write the installed release .sha256
	Root           string // optional filesystem root for server migration (default "/")
	UnitDir        string // optional systemd unit directory (default <Root>/etc/systemd/system)
	Runner         sys.Runner
}

func (u *Updater) binDir() string { return resolveBinDir(u.BinDir) }

func defaultUI(u *ui.UI, dryRun bool) *ui.UI {
	if u != nil {
		return u
	}
	return ui.New(ui.Options{DryRun: dryRun})
}

func defaultHTTPClient(c HTTPDoer) HTTPDoer {
	if c != nil {
		return c
	}
	return &http.Client{Timeout: 60 * time.Second}
}

type releaseTarget struct {
	binDir     string
	edition    string
	arch       string
	asset      string
	releaseURL string
}

func resolveReleaseTarget(binDir, edition, arch, baseURL, ref string) (releaseTarget, error) {
	binDir = resolveBinDir(binDir)
	if edition == "" {
		edition = DetectEdition(binDir)
	}
	if arch == "" {
		arch = runtime.GOARCH
	}
	normArch, err := normalizeArch(arch)
	if err != nil {
		return releaseTarget{}, err
	}
	asset, err := AssetName(edition, normArch)
	if err != nil {
		return releaseTarget{}, err
	}
	return releaseTarget{
		binDir:     binDir,
		edition:    edition,
		arch:       normArch,
		asset:      asset,
		releaseURL: ReleaseURL(baseURL, ref),
	}, nil
}

func (u *Updater) drySkip(what string) bool {
	uOut := defaultUI(u.UI, u.DryRun)
	if uOut.DrySkip(what) {
		return true
	}
	if u.DryRun {
		uOut.Info("[dry-run] %s", what)
		return true
	}
	return false
}

// Check fetches <asset>.sha256 and reports whether an update is available.
func (u *Updater) Check(ctx context.Context) (CheckResult, error) {
	target, err := resolveReleaseTarget(u.BinDir, u.Edition, u.Arch, u.BaseURL, u.Ref)
	if err != nil {
		return CheckResult{}, err
	}
	sumURL := target.releaseURL + "/" + target.asset + ".sha256"
	remoteSum, finalURL, err := fetchChecksum(ctx, defaultHTTPClient(u.HTTP), sumURL)
	if err != nil {
		return CheckResult{}, fmt.Errorf("Cannot reach %s: %w", target.releaseURL, err)
	}
	if remoteSum == "" {
		return CheckResult{}, fmt.Errorf("empty checksum from %s", sumURL)
	}

	remoteVer := parseRemoteVersion(u.Ref, finalURL)
	localSum := u.localChecksum(target.binDir, target.asset)

	res := CheckResult{
		Edition:        target.edition,
		Arch:           target.arch,
		Asset:          target.asset,
		ReleaseURL:     checkedReleaseURL(target.releaseURL, target.asset, finalURL),
		RemoteSHA256:   remoteSum,
		LocalSHA256:    localSum,
		RemoteVersion:  remoteVer,
		CurrentVersion: u.CurrentVersion,
	}

	switch {
	case localSum != "":
		res.UpdateAvailable = !strings.EqualFold(localSum, remoteSum)
	case remoteVer != "" && u.CurrentVersion != "" && u.CurrentVersion != "dev":
		res.UpdateAvailable = !sameVersion(u.CurrentVersion, remoteVer)
	default:
		res.UpdateAvailable = true
		if target.edition == EditionCLI {
			binPath := filepath.Join(target.binDir, "meow")
			if info, statErr := os.Stat(binPath); statErr == nil && info.Mode().IsRegular() {
				if got, sumErr := fileSum(binPath, "sha256"); sumErr == nil && strings.EqualFold(got, remoteSum) {
					res.UpdateAvailable = false
				}
			}
		}
	}
	return res, nil
}

// Run checks for an update and, unless checkOnly or DryRun is set or the user
// declines, downloads, verifies, extracts, and atomically installs it.
func (u *Updater) Run(ctx context.Context, checkOnly bool) error {
	uOut := defaultUI(u.UI, u.DryRun)
	res, err := u.Check(ctx)
	if err != nil {
		return err
	}
	if !res.UpdateAvailable {
		if u.CurrentVersion != "" {
			uOut.OK("meow-lemp is up to date (%s)", u.CurrentVersion)
		} else {
			uOut.OK("meow-lemp is up to date")
		}
		return nil
	}

	switch {
	case res.RemoteVersion != "" && res.CurrentVersion != "":
		uOut.Info("Update available: %s (%s -> %s)", res.Asset, res.CurrentVersion, res.RemoteVersion)
	case res.RemoteVersion != "":
		uOut.Info("Update available: %s (%s)", res.Asset, res.RemoteVersion)
	case res.CurrentVersion != "":
		uOut.Info("Update available: %s (current: %s)", res.Asset, res.CurrentVersion)
	default:
		uOut.Info("Update available: %s", res.Asset)
	}

	if checkOnly {
		uOut.Info("Run 'meow update' to install it.")
		return nil
	}
	if u.drySkip(fmt.Sprintf("would download and install %s from %s", res.Asset, res.ReleaseURL)) {
		return nil
	}

	ok, err := u.askUpdate(uOut)
	if err != nil {
		return err
	}
	if !ok {
		uOut.Info("Cancelled.")
		return nil
	}

	bins := editionBinaries(res.Edition)
	rel, err := fetchRelease(ctx, u.HTTP, res.ReleaseURL, res.Asset, res.RemoteSHA256, bins, nil)
	if err != nil {
		return err
	}
	defer rel.Cleanup()

	if err := installBinaries(rel.Dir, u.binDir(), bins); err != nil {
		return err
	}
	if _, err := MigrateServer(ctx, MigrateOptions{
		Root:    u.Root,
		BinDir:  u.binDir(),
		UnitDir: u.UnitDir,
		Edition: res.Edition,
		Runner:  u.Runner,
		UI:      uOut,
		DryRun:  u.DryRun,
	}); err != nil {
		return err
	}
	if u.ChecksumPath != "" {
		if err := os.MkdirAll(filepath.Dir(u.ChecksumPath), 0o755); err != nil {
			return err
		}
		if err := sys.WriteFile(u.ChecksumPath, []byte(strings.ToLower(rel.SHA256)+"  "+res.Asset+"\n"), 0o644); err != nil {
			return err
		}
	}

	uOut.OK("meow-lemp updated. Existing sites keep their current vhosts; new sites use the new templates.")
	return nil
}

func (u *Updater) askUpdate(uOut *ui.UI) (bool, error) {
	if u.Prompter == nil {
		return false, ui.ErrNoInput
	}
	p := u.Prompter
	if p.UI == nil {
		cp := *p
		cp.UI = uOut
		p = &cp
	}
	return p.AskYN("UPDATE", "Update now?", true)
}

func (u *Updater) localChecksum(binDir, asset string) string {
	if u.LocalSHA256 != "" {
		return strings.TrimSpace(u.LocalSHA256)
	}
	candidates := []string{}
	if u.ChecksumPath != "" {
		candidates = append(candidates, u.ChecksumPath)
	}
	candidates = append(candidates,
		filepath.Join(binDir, asset+".sha256"),
		filepath.Join(binDir, "."+asset+".sha256"),
	)
	for _, p := range candidates {
		if b, err := os.ReadFile(p); err == nil {
			if fields := strings.Fields(string(b)); len(fields) > 0 {
				return fields[0]
			}
		}
	}
	return ""
}

func parseRemoteVersion(ref, finalURL string) string {
	ref = strings.Trim(strings.TrimSpace(ref), "/")
	if ref != "" && ref != "latest" {
		return ref
	}
	if m := githubReleaseTagRe.FindStringSubmatch(finalURL); len(m) == 2 {
		return m[1]
	}
	if m := releaseTagRe.FindStringSubmatch(finalURL); len(m) == 2 && m[1] != "permalink" {
		return m[1]
	}
	return ""
}

func checkedReleaseURL(base, asset, checksumURL string) string {
	source, err := url.Parse(base)
	if err != nil {
		return base
	}
	// An arbitrary mirror can redirect its checksum and archive independently.
	// Resolve tagged siblings only for recognized mutable release paths.
	sourcePath, ok := strings.CutSuffix(source.EscapedPath(), "/latest/download")
	if !ok {
		sourcePath, ok = strings.CutSuffix(source.EscapedPath(), "/permalink/downloads")
	}
	if !ok || !strings.HasSuffix(sourcePath, "/releases") {
		return base
	}
	resolved, err := url.Parse(checksumURL)
	if err != nil || resolved.Scheme != source.Scheme || resolved.Host != source.Host ||
		resolved.RawQuery != "" || resolved.ForceQuery || resolved.Fragment != "" {
		return base
	}
	tagged, ok := strings.CutSuffix(resolved.EscapedPath(), "/"+asset+".sha256")
	if !ok || parseRemoteVersion("", tagged) == "" {
		return base
	}
	for _, pattern := range []*regexp.Regexp{githubReleaseTagRe, releaseTagRe} {
		if match := pattern.FindStringIndex(tagged); match != nil &&
			match[1] == len(tagged) && tagged[:match[0]]+"/releases" == sourcePath {
			return strings.TrimSuffix(checksumURL, "/"+asset+".sha256")
		}
	}
	return base
}

func sameVersion(a, b string) bool {
	return strings.TrimPrefix(strings.TrimSpace(a), "v") == strings.TrimPrefix(strings.TrimSpace(b), "v")
}

// VerifiedRelease holds the requested binaries from a checksum-verified archive.
type VerifiedRelease struct {
	Dir    string
	SHA256 string
	tmpDir string
}

// Cleanup removes the staged release files.
func (r VerifiedRelease) Cleanup() { _ = os.RemoveAll(r.tmpDir) }

// ReleaseChecksumError reports failure to retrieve the checksum or verify the archive.
type ReleaseChecksumError struct{ err error }

func (e *ReleaseChecksumError) Error() string { return e.err.Error() }
func (e *ReleaseChecksumError) Unwrap() error { return e.err }

// MissingReleaseBinaryError reports a missing required binary.
type MissingReleaseBinaryError struct{ Name string }

func (e *MissingReleaseBinaryError) Error() string {
	return fmt.Sprintf("bad archive: %s missing or not a regular file", e.Name)
}

// FetchRelease downloads an asset and its .sha256 sidecar, verifies the
// archive, and extracts the requested binaries into private staging.
// The caller must call Cleanup on success. verified runs after checksum
// verification and before extraction, if provided.
func FetchRelease(ctx context.Context, client HTTPDoer, releaseURL, asset string, binaries []string, verified func()) (VerifiedRelease, error) {
	return fetchRelease(ctx, client, releaseURL, asset, "", binaries, verified)
}

// A non-empty wantSum pins staging to the checksum retrieved during Check.
func fetchRelease(ctx context.Context, client HTTPDoer, releaseURL, asset, wantSum string, binaries []string, verified func()) (VerifiedRelease, error) {
	if !validReleaseName(asset) {
		return VerifiedRelease{}, fmt.Errorf("invalid release asset name %q", asset)
	}
	for _, name := range binaries {
		if !validReleaseName(name) {
			return VerifiedRelease{}, fmt.Errorf("invalid release binary name %q", name)
		}
	}
	client = defaultHTTPClient(client)
	tmpDir, err := os.MkdirTemp("", "meow-release-*")
	if err != nil {
		return VerifiedRelease{}, err
	}
	rel := VerifiedRelease{Dir: filepath.Join(tmpDir, "extract"), tmpDir: tmpDir}
	keep := false
	defer func() {
		if !keep {
			rel.Cleanup()
		}
	}()

	assetURL := releaseURL + "/" + asset
	if wantSum == "" {
		wantSum, _, err = fetchChecksum(ctx, client, assetURL+".sha256")
		if err != nil {
			return VerifiedRelease{}, &ReleaseChecksumError{err: fmt.Errorf("Cannot reach %s: %w", releaseURL, err)}
		}
	}
	tgzPath := filepath.Join(tmpDir, asset)
	if err := downloadToFile(ctx, client, assetURL, tgzPath); err != nil {
		return VerifiedRelease{}, fmt.Errorf("Cannot download %s from %s: %w", asset, releaseURL, err)
	}
	if err := VerifySum(tgzPath, "sha256", wantSum); err != nil {
		return VerifiedRelease{}, &ReleaseChecksumError{err: err}
	}
	if verified != nil {
		verified()
	}
	if err := os.Mkdir(rel.Dir, 0o755); err != nil {
		return VerifiedRelease{}, err
	}
	if err := extractBinaries(tgzPath, rel.Dir, binaries); err != nil {
		return VerifiedRelease{}, err
	}
	rel.SHA256 = wantSum
	keep = true
	return rel, nil
}

func validReleaseName(name string) bool {
	return name != "" && name != "." && name != ".." &&
		!strings.ContainsAny(name, "/\\") && url.PathEscape(name) == name
}

func fetchChecksum(ctx context.Context, client HTTPDoer, url string) (sum, finalURL string, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", "", err
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", "", fmt.Errorf("HTTP %d fetching %s", resp.StatusCode, url)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxChecksumBytes))
	if err != nil {
		return "", "", err
	}
	if resp.Request != nil && resp.Request.URL != nil {
		finalURL = resp.Request.URL.String()
		for request := resp.Request; request != nil; request = request.Response.Request {
			if request.URL != nil && parseRemoteVersion("", request.URL.EscapedPath()) != "" {
				finalURL = request.URL.String()
				break
			}
			if request.Response == nil {
				break
			}
		}
	}
	if fields := strings.Fields(string(b)); len(fields) > 0 {
		sum = fields[0]
	}
	return sum, finalURL, nil
}

func downloadToFile(ctx context.Context, client HTTPDoer, url, dst string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("HTTP %d fetching %s", resp.StatusCode, url)
	}
	f, err := os.Create(dst)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(f, resp.Body)
	closeErr := f.Close()
	if copyErr != nil {
		os.Remove(dst)
		return copyErr
	}
	if closeErr != nil {
		os.Remove(dst)
		return closeErr
	}
	return nil
}

func extractBinaries(tgzPath, dstDir string, names []string) error {
	want := make(map[string]bool, len(names))
	for _, n := range names {
		want[n] = true
	}
	got := make(map[string]bool, len(names))

	f, err := os.Open(tgzPath)
	if err != nil {
		return err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	defer gz.Close()

	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		clean := path.Clean(hdr.Name)
		if hdr.Typeflag == tar.TypeDir && clean == "." {
			continue
		}
		if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") || strings.HasPrefix(clean, "/") {
			return fmt.Errorf("bad archive: unsafe path %q", hdr.Name)
		}
		base := path.Base(clean)
		if !want[base] {
			continue
		}
		if got[base] {
			return fmt.Errorf("bad archive: duplicate entry for %s", base)
		}
		if hdr.Typeflag != tar.TypeReg {
			return fmt.Errorf("bad archive: %s is not a regular file", base)
		}
		if err := writeExtractedFile(filepath.Join(dstDir, base), tr); err != nil {
			return err
		}
		got[base] = true
	}

	for _, n := range names {
		if !got[n] {
			return &MissingReleaseBinaryError{Name: n}
		}
		info, err := os.Lstat(filepath.Join(dstDir, n))
		if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return &MissingReleaseBinaryError{Name: n}
		}
	}
	return nil
}

func writeExtractedFile(dst string, r io.Reader) error {
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return err
	}
	n, copyErr := io.Copy(out, io.LimitReader(r, maxBinaryBytes+1))
	closeErr := out.Close()
	if copyErr != nil {
		return copyErr
	}
	if closeErr != nil {
		return closeErr
	}
	if n > maxBinaryBytes {
		return fmt.Errorf("bad archive: %s exceeds maximum binary size", filepath.Base(dst))
	}
	return nil
}

// InstallBinary atomically installs src to dst with mode 0755 by staging a
// temporary file in dst's directory and renaming it into place.
func InstallBinary(src, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	tmp, err := stageBinary(src, dst)
	if err != nil {
		return err
	}
	if err := unlinkIfSymlink(dst); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, dst); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

func unlinkIfSymlink(dst string) error {
	info, err := os.Lstat(dst)
	if err == nil && info.Mode()&os.ModeSymlink != 0 {
		return os.Remove(dst)
	}
	return nil
}

func installBinaries(srcDir, binDir string, names []string) error {
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		return err
	}
	type stagedPair struct{ tmp, dst string }
	staged := make([]stagedPair, 0, len(names))
	cleanup := func() {
		for _, s := range staged {
			os.Remove(s.tmp)
		}
	}
	for _, n := range names {
		dst := filepath.Join(binDir, n)
		tmp, err := stageBinary(filepath.Join(srcDir, n), dst)
		if err != nil {
			cleanup()
			return err
		}
		staged = append(staged, stagedPair{tmp: tmp, dst: dst})
	}
	for _, s := range staged {
		if err := unlinkIfSymlink(s.dst); err != nil {
			cleanup()
			return err
		}
		if err := os.Rename(s.tmp, s.dst); err != nil {
			cleanup()
			return err
		}
	}
	return nil
}

func stageBinary(src, dst string) (string, error) {
	in, err := os.Open(src)
	if err != nil {
		return "", err
	}
	defer in.Close()

	tmp, err := os.CreateTemp(filepath.Dir(dst), "."+filepath.Base(dst)+".new.*")
	if err != nil {
		return "", err
	}
	tmpName := tmp.Name()
	_, copyErr := io.Copy(tmp, in)
	var syncErr error
	if copyErr == nil {
		syncErr = tmp.Sync()
	}
	closeErr := tmp.Close()
	chmodErr := os.Chmod(tmpName, 0o755)
	for _, e := range []error{copyErr, syncErr, closeErr, chmodErr} {
		if e != nil {
			os.Remove(tmpName)
			return "", e
		}
	}
	return tmpName, nil
}
