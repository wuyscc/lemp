package versions

import (
	"bytes"
	"compress/gzip"
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/ulikunitz/xz"

	"meow/internal/core/sys"
	"meow/internal/core/ui"
)

type legacyHTTP map[string][]byte

func (h legacyHTTP) Do(req *http.Request) (*http.Response, error) {
	body, ok := h[req.URL.String()]
	status := http.StatusNotFound
	if ok {
		status = http.StatusOK
	}
	return &http.Response{StatusCode: status, Body: io.NopCloser(bytes.NewReader(body))}, nil
}

type legacyFixtureDistro struct {
	apt, remi string
}

func (d legacyFixtureDistro) Info() sys.OSInfo {
	return sys.OSInfo{ID: "fixture", Major: 1, Arch: "amd64"}
}
func (d legacyFixtureDistro) RepoProbeURL(_, _ string) string { return "" }
func (d legacyFixtureDistro) PHPIndexURL() string             { return d.apt }
func (d legacyFixtureDistro) PHPRemiIndexURL() string         { return d.remi }
func (d legacyFixtureDistro) PHPRequiredPackages(v string) []string {
	return []string{"php" + v + "-fpm", "php" + v + "-cli"}
}

func compressed(t *testing.T, body string) []byte {
	t.Helper()
	var result bytes.Buffer
	w := gzip.NewWriter(&result)
	if _, err := io.WriteString(w, body); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return result.Bytes()
}

func compressedXZ(t *testing.T, body string) []byte {
	t.Helper()
	var result bytes.Buffer
	w, err := xz.NewWriter(&result)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(w, body); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return result.Bytes()
}

func TestLegacyPHPRequiresFullPackageSet(t *testing.T) {
	const eol = "https://eol.example/php.json"
	for _, tc := range []struct {
		name   string
		distro legacyFixtureDistro
		data   legacyHTTP
	}{
		{
			name:   "apt",
			distro: legacyFixtureDistro{apt: "https://apt.example/Packages.gz"},
			data: legacyHTTP{
				"https://apt.example/Packages.gz": compressed(t, "Package: php5.6-fpm\n\nPackage: php5.6-cli\n\nPackage: php7.2-fpm\n\n"),
			},
		},
		{
			name:   "remi",
			distro: legacyFixtureDistro{remi: "https://rpm.example/repodata/repomd.xml"},
			data: legacyHTTP{
				"https://rpm.example/repodata/repomd.xml":     []byte(`<repomd><data type="primary"><location href="repodata/primary.xml.xz"/></data></repomd>`),
				"https://rpm.example/repodata/primary.xml.xz": compressedXZ(t, `<metadata><package><name>php5.6-fpm</name></package><package><name>php5.6-cli</name></package><package><name>php7.2-fpm</name></package></metadata>`),
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.data[eol] = []byte(`[{"cycle":"7.2","eol":"2020-11-30"},{"cycle":"5.6","eol":true},{"cycle":"8.4","eol":"2028-12-31"}]`)
			f := Finder{HTTP: tc.data, Distro: tc.distro, CacheDir: t.TempDir(), EOLURL: "https://eol.example", Now: time.Now}
			catalog, err := f.PHPCatalog(context.Background(), PHPLegacy)
			legacy := catalog.Entries
			if err != nil || len(legacy) != 1 || legacy[0].Version != "5.6" || legacy[0].Evidence != PHPVerifiedRecipe {
				t.Fatalf("legacy = %+v, err = %v", legacy, err)
			}
			if err := f.ValidatePHPInstall(context.Background(), "5.6", false); err == nil || !strings.Contains(err.Error(), "opt-in") {
				t.Fatalf("legacy install should require opt-in; got %v", err)
			}
			if err := f.ValidatePHPInstall(context.Background(), "5.6", true); err != nil {
				t.Fatalf("verified legacy install rejected: %v", err)
			}
			if err := f.ValidatePHPInstall(context.Background(), "7.2", true); err == nil {
				t.Fatal("legacy version with FPM but without required CLI package accepted")
			}
			f.Refresh = true
			delete(tc.data, eol)
			if _, err := f.PHPCatalog(context.Background(), PHPLegacy); err == nil {
				t.Fatal("unverified legacy data accepted after explicit refresh")
			}
		})
	}
}

type countingPHPHTTP struct {
	legacyHTTP
	requests map[string]int
}

func (h countingPHPHTTP) Do(req *http.Request) (*http.Response, error) {
	h.requests[req.URL.String()]++
	return h.legacyHTTP.Do(req)
}

func TestPHPCatalogSharesAdvancedEvidence(t *testing.T) {
	const eol = "https://eol.example/php.json"
	const apt = "https://apt.example/Packages.gz"
	http := countingPHPHTTP{
		legacyHTTP: legacyHTTP{
			eol: []byte(`[{"cycle":"8.4","eol":"2028-12-31"},{"cycle":"7.4","eol":false},{"cycle":"5.6","eol":true}]`),
			apt: compressed(t, "Package: php8.4-fpm\n\nPackage: php7.4-fpm\n\nPackage: php5.6-fpm\n\nPackage: php5.6-cli\n\n"),
		},
		requests: map[string]int{},
	}
	f := Finder{
		HTTP: http, Distro: legacyFixtureDistro{apt: apt}, CacheDir: t.TempDir(), EOLURL: "https://eol.example",
		Now: func() time.Time { return time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC) },
	}
	catalog, err := f.PHPCatalog(context.Background(), PHPAdvanced)
	if err != nil {
		t.Fatal(err)
	}
	if http.requests[eol] != 1 || http.requests[apt] != 1 {
		t.Fatalf("advanced discovery made redundant lookups: %+v", http.requests)
	}
	if len(catalog.Entries) != 2 || catalog.Recommended != "8.4" {
		t.Fatalf("expected one supported and one installable EOL version, got %+v", catalog)
	}
	if catalog.Entries[0].Evidence != PHPRepositoryProbe || catalog.Entries[1].Evidence != PHPVerifiedRecipe || !catalog.Entries[1].IsLegacy() {
		t.Fatalf("unexpected catalog evidence: %+v", catalog.Entries)
	}
}

func TestPickExcludingRejectsDuplicatePreset(t *testing.T) {
	f := Finder{}
	for _, version := range []string{"5.6", "8.4"} {
		for _, allowEOL := range []bool{false, true} {
			p := &ui.Prompter{Getenv: func(string) string { return version }}
			_, err := f.PickExcluding(context.Background(), p, "PHP_EXTRA_VERSION", "php", "Additional PHP version", allowEOL, []string{version})
			if err == nil || !strings.Contains(err.Error(), "already been selected") {
				t.Errorf("PHP %s, allowEOL=%v: expected duplicate error, got %v", version, allowEOL, err)
			}
		}
	}
}
