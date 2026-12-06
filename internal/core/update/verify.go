//lint:file-ignore ST1005 error texts match the bash oracle (init/lib/verify.sh)

package update

import (
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"meow/internal/core/ui"
)

func newHash(algo string) (hash.Hash, error) {
	switch strings.ToLower(algo) {
	case "sha1":
		return sha1.New(), nil
	case "sha256":
		return sha256.New(), nil
	case "sha384":
		return sha512.New384(), nil
	case "sha512":
		return sha512.New(), nil
	default:
		return nil, fmt.Errorf("unsupported checksum algorithm: %s", algo)
	}
}

func fileSum(path, algo string) (string, error) {
	h, err := newHash(algo)
	if err != nil {
		return "", err
	}
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// VerifySum checks that path's digest under algo (sha1, sha256, sha384, sha512)
// matches want. It fails with "Checksum mismatch for <base> - not installing."
// when want is empty or does not match.
func VerifySum(path, algo, want string) error {
	got, err := fileSum(path, algo)
	if err != nil {
		return err
	}
	want = strings.TrimSpace(want)
	if want == "" || !strings.EqualFold(got, want) {
		return fmt.Errorf("Checksum mismatch for %s - not installing.", filepath.Base(path))
	}
	return nil
}

// VerifyOptions configures VerifyBinary.
type VerifyOptions struct {
	HTTP         HTTPDoer
	UI           *ui.UI
	BaseURL      string
	Ref          string
	Arch         string
	Edition      string            // "cli" or "full"; defaults to DetectEdition(BinDir)
	BinDir       string            // default /usr/local/bin
	LocalSums    map[string]string // optional filename -> expected sha256 (offline check)
	ChecksumFile string            // optional path to local "<sha256>  <name>" checksum file
}

func (o VerifyOptions) ui() *ui.UI {
	if o.UI != nil {
		return o.UI
	}
	return ui.New(ui.Options{})
}

func (o VerifyOptions) httpClient() HTTPDoer {
	if o.HTTP != nil {
		return o.HTTP
	}
	return &http.Client{Timeout: 60 * time.Second}
}

// VerifyBinary compares the installed meow binary (and lemp-panel for full)
// SHA-256 against the published release tarball .sha256 or local checksums.
func VerifyBinary(ctx context.Context, opts VerifyOptions) error {
	u := opts.ui()
	binDir := resolveBinDir(opts.BinDir)

	if opts.ChecksumFile != "" || len(opts.LocalSums) > 0 {
		expected, order, err := loadLocalExpected(opts.ChecksumFile, opts.LocalSums)
		if err != nil {
			return err
		}
		return verifyExpectedFiles(u, binDir, order, expected)
	}

	edition := opts.Edition
	if edition == "" {
		edition = DetectEdition(binDir)
	}
	arch := opts.Arch
	if arch == "" {
		arch = runtime.GOARCH
	}
	asset, err := AssetName(edition, arch)
	if err != nil {
		return err
	}
	relURL := ReleaseURL(opts.BaseURL, opts.Ref)

	tmpDir, err := os.MkdirTemp("", "meow-verify-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmpDir)

	client := opts.httpClient()
	wantTarSum, _, err := fetchChecksum(ctx, client, relURL+"/"+asset+".sha256")
	if err != nil {
		return fmt.Errorf("Cannot reach %s: %w", relURL, err)
	}
	tgzPath := filepath.Join(tmpDir, asset)
	if err := downloadToFile(ctx, client, relURL+"/"+asset, tgzPath); err != nil {
		return fmt.Errorf("Cannot download %s from %s: %w", asset, relURL, err)
	}
	if err := VerifySum(tgzPath, "sha256", wantTarSum); err != nil {
		return err
	}

	extractDir := filepath.Join(tmpDir, "extract")
	if err := os.MkdirAll(extractDir, 0o755); err != nil {
		return err
	}
	bins := editionBinaries(edition)
	if err := extractBinaries(tgzPath, extractDir, bins); err != nil {
		return err
	}

	expected := make(map[string]string, len(bins))
	for _, name := range bins {
		sum, err := fileSum(filepath.Join(extractDir, name), "sha256")
		if err != nil {
			return err
		}
		expected[name] = sum
	}
	return verifyExpectedFiles(u, binDir, bins, expected)
}

func loadLocalExpected(checksumFile string, localSums map[string]string) (map[string]string, []string, error) {
	expected := make(map[string]string)
	var order []string
	if checksumFile != "" {
		b, err := os.ReadFile(checksumFile)
		if err != nil {
			return nil, nil, err
		}
		for _, line := range strings.Split(string(b), "\n") {
			line = strings.TrimSpace(line)
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			fields := strings.Fields(line)
			if len(fields) < 2 {
				return nil, nil, fmt.Errorf("malformed checksum line in %s: %q", checksumFile, line)
			}
			name := strings.TrimPrefix(fields[1], "*")
			if _, seen := expected[name]; !seen {
				order = append(order, name)
			}
			expected[name] = fields[0]
		}
	}
	if len(localSums) > 0 {
		keys := make([]string, 0, len(localSums))
		for k := range localSums {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		for _, k := range keys {
			if _, seen := expected[k]; !seen {
				order = append(order, k)
			}
			expected[k] = localSums[k]
		}
	}
	return expected, order, nil
}

func verifyExpectedFiles(u *ui.UI, binDir string, names []string, expected map[string]string) error {
	bad := false
	for _, name := range names {
		want := strings.TrimSpace(expected[name])
		p := filepath.Join(binDir, name)
		info, err := os.Stat(p)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				u.Info("missing  %s", name)
				bad = true
				continue
			}
			return err
		}
		if info.IsDir() {
			u.Info("missing  %s", name)
			bad = true
			continue
		}
		got, err := fileSum(p, "sha256")
		if err != nil {
			return err
		}
		if want == "" || !strings.EqualFold(got, want) {
			u.Info("modified %s", name)
			bad = true
			continue
		}
		u.OK("%s verified", name)
	}
	if bad {
		return errors.New("verification failed")
	}
	return nil
}
