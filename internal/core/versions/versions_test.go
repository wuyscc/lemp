package versions

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"meow/internal/core/sys"
	"meow/internal/core/ui"
)

const fixtures = "../../../testdata/fixtures"

type fakeDistro struct {
	base string
}

func (d fakeDistro) Info() sys.OSInfo {
	return sys.OSInfo{ID: "debian", Version: "12", Major: 12, Family: "debian", Codename: "bookworm", Arch: "x86_64"}
}
func (d fakeDistro) RepoProbeURL(p, v string) string {
	if p == "php" {
		return ""
	}
	return d.base + "/probe/" + p + "/" + v
}
func (d fakeDistro) PHPIndexURL() string { return d.base + "/php/Packages.gz" }

func (d fakeDistro) PHPRequiredPackages(v string) []string {
	return []string{"php" + v + "-fpm", "php" + v + "-cli"}
}

type env struct {
	t        *testing.T
	srv      *httptest.Server
	f        *Finder
	out      *bytes.Buffer
	errb     *bytes.Buffer
	eolDown  atomic.Bool
	transErr atomic.Bool // 11.4 answers 503
	idxGets  atomic.Int32
	eolGets  atomic.Int32
	idxDown  atomic.Bool  // index answers 503
	flaky    atomic.Int32 // /probe/flaky/*: 503 for the first N requests
	sleeps   atomic.Int32
	cache    string
}

func newEnv(t *testing.T) *env {
	e := &env{t: t, out: &bytes.Buffer{}, errb: &bytes.Buffer{}, cache: t.TempDir()}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		e.eolGets.Add(1)
		if e.eolDown.Load() {
			http.Error(w, "down", 500)
			return
		}
		b, err := os.ReadFile(filepath.Join(fixtures, filepath.Base(r.URL.Path)))
		if err != nil {
			http.NotFound(w, r)
			return
		}
		w.Write(b)
	})
	mux.HandleFunc("/probe/", func(w http.ResponseWriter, r *http.Request) {
		v := filepath.Base(r.URL.Path)
		switch {
		case v == "11.4" && e.transErr.Load():
			w.WriteHeader(503)
		case v == "11.4" || v == "8.5":
			w.WriteHeader(404)
		case v == "flaky":
			if e.flaky.Add(-1) >= 0 {
				w.WriteHeader(503)
				return
			}
			w.WriteHeader(200)
		case v == "redir":
			http.Redirect(w, r, "/probe/x/ok", http.StatusFound)
		default:
			w.WriteHeader(200)
		}
	})
	mux.HandleFunc("/php/Packages.gz", func(w http.ResponseWriter, r *http.Request) {
		e.idxGets.Add(1)
		if e.idxDown.Load() {
			w.WriteHeader(503)
			return
		}
		var sb strings.Builder
		for _, v := range []string{"8.6", "8.4", "8.3", "8.2", "8.1", "8.0", "7.4"} { // no 8.5
			sb.WriteString("Package: php" + v + "-fpm\nVersion: 1\n\nPackage: php" + v + "-cli\n\n")
		}
		var gz bytes.Buffer
		zw := gzip.NewWriter(&gz)
		zw.Write([]byte(sb.String()))
		zw.Close()
		w.Write(gz.Bytes())
	})
	e.srv = httptest.NewServer(mux)
	t.Cleanup(e.srv.Close)
	u := ui.New(ui.Options{Out: e.out, Err: e.errb, DebugDir: "/nonexistent-meow-test"})
	e.f = &Finder{
		HTTP: e.srv.Client(), Distro: fakeDistro{base: e.srv.URL}, UI: u,
		CacheDir: e.cache, EOLURL: e.srv.URL + "/api", TTL: 24 * time.Hour,
		Now:   func() time.Time { return time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC) },
		Sleep: func(context.Context, time.Duration) error { e.sleeps.Add(1); return nil },
	}
	return e
}

func (e *env) prompter(env map[string]string) *ui.Prompter {
	m := map[string]string{"MEOW_YES": "1"}
	for k, v := range env {
		m[k] = v
	}
	return &ui.Prompter{UI: e.f.UI, Getenv: func(k string) string { return m[k] }}
}

func (e *env) pick(env map[string]string, product string, allowEOL bool) (string, error) {
	return e.f.Pick(context.Background(), e.prompter(env), "V", product, "q", allowEOL)
}

func versionsOf(r Result) []string {
	var s []string
	for _, row := range r.Rows {
		s = append(s, row.Version)
	}
	return s
}

func has(vs []string, v string) bool {
	for _, x := range vs {
		if x == v {
			return true
		}
	}
	return false
}

func TestStatus(t *testing.T) {
	today := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct{ name, eol, want string }{
		{"supported", "2029-06-12", "supported"},
		{"ends soon", "2027-03-01", "ends soon"},
		{"EOL", "2026-07-06", "EOL"},
		{"no date", "", "supported"},
		{"false literal", "false", "supported"},
	} {
		if got := Status(tc.eol, today); got != tc.want {
			t.Errorf("%s: got %q want %q", tc.name, got, tc.want)
		}
	}
}

func TestLoadMariaDB(t *testing.T) {
	e := newEnv(t)
	r, err := e.f.Load(context.Background(), "mariadb")
	if err != nil {
		t.Fatal(err)
	}
	vs := versionsOf(r)
	if r.Source != "live" {
		t.Errorf("source %q", r.Source)
	}
	if has(vs, "11.4") {
		t.Error("repo-less 11.4 not dropped")
	}
	if vs[0] != "12.3" {
		t.Errorf("newest first: %v", vs)
	}
	if has(vs, "5.5") {
		t.Error("5.5 present")
	}
	if !r.Rows[0].Verified {
		t.Error("live rows must be verified")
	}
	b, err := os.ReadFile(filepath.Join(e.cache, "mariadb.debian12.rows"))
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(b), "\n"); n != len(r.Rows) {
		t.Errorf("cache rows %d want %d", n, len(r.Rows))
	}
	// offline uses cache
	os.Chtimes(filepath.Join(e.cache, "mariadb.debian12.rows"), e.f.Now(), e.f.Now())
	e.f.EOLURL = e.srv.URL + "/api" // reachable, but a fresh cache must skip the fetch
	before := e.eolGets.Load()
	r, err = e.f.Load(context.Background(), "mariadb")
	if e.eolGets.Load() != before {
		t.Error("fresh cache still fetched the JSON")
	}
	if err != nil || r.Source != "cache" {
		t.Errorf("offline: %v %q", err, r.Source)
	}
	if len(r.Rows) != len(vs) || !r.Rows[0].Verified || r.Rows[0].Version != "12.3" || r.Rows[0].EOL != "2029-06-12" {
		t.Errorf("cache roundtrip: %+v", r.Rows[0])
	}
}

func TestOfflineNoCacheFallback(t *testing.T) {
	e := newEnv(t)
	e.f.EOLURL = "file:///nonexistent"
	r, err := e.f.Load(context.Background(), "mysql")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(r.Source, "built-in") {
		t.Errorf("source %q", r.Source)
	}
	if r.Rows[0].Verified {
		t.Error("fallback rows must be unverified")
	}
	if r.Rows[0].Version != "9.7" {
		t.Errorf("rows %v", versionsOf(r))
	}
}

func TestStaleCacheWhenOffline(t *testing.T) {
	e := newEnv(t)
	if _, err := e.f.Load(context.Background(), "mariadb"); err != nil {
		t.Fatal(err)
	}
	old := e.f.Now().Add(-72 * time.Hour)
	os.Chtimes(filepath.Join(e.cache, "mariadb.debian12.rows"), old, old)
	e.eolDown.Store(true)
	r, err := e.f.Load(context.Background(), "mariadb")
	if err != nil || r.Source != "stale cache" {
		t.Errorf("%v %q", err, r.Source)
	}
}

func TestRefreshIgnoresCache(t *testing.T) {
	e := newEnv(t)
	e.f.Load(context.Background(), "mariadb")
	if e.eolGets.Load() != 1 {
		t.Fatalf("first load gets %d", e.eolGets.Load())
	}
	e.f.Load(context.Background(), "mariadb")
	if e.eolGets.Load() != 1 {
		t.Errorf("fresh cache fetched again: %d", e.eolGets.Load())
	}
	e.f.Refresh = true
	r, err := e.f.Load(context.Background(), "mariadb")
	if err != nil || r.Source != "live" || e.eolGets.Load() != 2 {
		t.Errorf("%v %q gets=%d", err, r.Source, e.eolGets.Load())
	}
}

func TestTransientProbeNotCached(t *testing.T) {
	e := newEnv(t)
	e.transErr.Store(true)
	r, err := e.f.Load(context.Background(), "mariadb")
	if err != nil {
		t.Fatal(err)
	}
	if r.Source != "live" {
		t.Errorf("source %q", r.Source)
	}
	if ents, _ := os.ReadDir(e.cache); len(ents) != 0 {
		t.Errorf("transient result was cached: %v", ents)
	}
	if !strings.Contains(e.errb.String(), "not cached") {
		t.Errorf("no warning: %q", e.errb.String())
	}
	if e.sleeps.Load() != 1 {
		t.Errorf("retries %d want 1", e.sleeps.Load())
	}
}

func TestPHPIndexFailureTransient(t *testing.T) {
	e := newEnv(t)
	e.idxDown.Store(true)
	_, err := e.f.Load(context.Background(), "php")
	want := "Could not reach the official php repository (network error). Try again later."
	if err == nil || err.Error() != want {
		t.Errorf("got %v", err)
	}
	if ents, _ := os.ReadDir(e.cache); len(ents) != 0 {
		t.Errorf("cached: %v", ents)
	}
	if e.idxGets.Load() != 2 {
		t.Errorf("index attempts %d want 2 (one retry)", e.idxGets.Load())
	}
}

type timeoutDoer struct{ calls atomic.Int32 }

func (d *timeoutDoer) Do(r *http.Request) (*http.Response, error) {
	d.calls.Add(1)
	<-r.Context().Done()
	return nil, r.Context().Err()
}

func TestProbeTimeoutIsTransient(t *testing.T) {
	e := newEnv(t)
	d := &timeoutDoer{}
	e.f.HTTP = d
	e.f.Timeout = 20 * time.Millisecond
	st := &probeState{}
	if e.f.headOK(context.Background(), st, "http://x/probe") || !st.transient {
		t.Error("timeout must be transient")
	}
	if d.calls.Load() != 2 {
		t.Errorf("attempts %d want 2", d.calls.Load())
	}
}

func TestRetryOnce(t *testing.T) {
	e := newEnv(t)
	st := &probeState{}
	e.flaky.Store(1)
	if !e.f.headOK(context.Background(), st, e.srv.URL+"/probe/x/flaky") || st.transient {
		t.Error("503 then 200 must be ok and not transient")
	}
	if e.sleeps.Load() != 1 {
		t.Errorf("sleeps %d", e.sleeps.Load())
	}
	e.flaky.Store(2)
	st = &probeState{}
	if e.f.headOK(context.Background(), st, e.srv.URL+"/probe/x/flaky") || !st.transient {
		t.Error("two 503 must be transient")
	}
	// a 404 is never retried
	e.sleeps.Store(0)
	e.f.headOK(context.Background(), &probeState{}, e.srv.URL+"/probe/x/11.4")
	if e.sleeps.Load() != 0 {
		t.Error("404 retried")
	}
}

type allDown struct{ fakeDistro }

func (d allDown) RepoProbeURL(p, v string) string { return d.base + "/probe/x/flaky" }

func TestAllTransientIsNetworkError(t *testing.T) {
	e := newEnv(t)
	e.f.Distro = allDown{fakeDistro{base: e.srv.URL}}
	e.flaky.Store(1000)
	_, err := e.f.Load(context.Background(), "mysql")
	want := "Could not reach the official mysql repository (network error). Try again later."
	if err == nil || err.Error() != want {
		t.Errorf("got %v", err)
	}
}

func TestWriteCacheAtomicFailure(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "m.rows")
	rows := []Row{{Version: "1.0", LTS: true, Verified: true}}
	if err := writeCache(dir, path, rows); err != nil {
		t.Fatal(err)
	}
	orig, _ := os.ReadFile(path)
	// target is a non-empty directory: rename must fail
	bad := filepath.Join(dir, "bad.rows")
	os.MkdirAll(filepath.Join(bad, "sub"), 0o755)
	if err := writeCache(dir, bad, rows); err == nil {
		t.Fatal("expected rename failure")
	}
	ents, _ := os.ReadDir(dir)
	for _, en := range ents {
		if strings.HasPrefix(en.Name(), ".rows-") {
			t.Errorf("temp left behind: %s", en.Name())
		}
	}
	// an unwritable dir leaves the existing cache untouched
	os.Chmod(dir, 0o555)
	defer os.Chmod(dir, 0o755)
	if os.Geteuid() != 0 {
		if err := writeCache(dir, path, []Row{{Version: "9.9"}}); err == nil {
			t.Error("expected failure in read-only dir")
		}
	}
	now, _ := os.ReadFile(path)
	if string(now) != string(orig) {
		t.Errorf("existing cache changed: %q", now)
	}
}

type noRepo struct{ fakeDistro }

func (noRepo) RepoProbeURL(p, v string) string { return "" }

func TestNoRepoIsErrorNotFallback(t *testing.T) {
	e := newEnv(t)
	e.f.Distro = noRepo{fakeDistro{base: e.srv.URL}}
	_, err := e.f.Load(context.Background(), "mysql")
	want := "The official mysql repository has no packages for debian 12 on x86_64. Choose another engine/version."
	if err == nil || err.Error() != want {
		t.Errorf("got %v", err)
	}
}

func TestPickDefaults(t *testing.T) {
	e := newEnv(t)
	if v, err := e.pick(nil, "mariadb", false); err != nil || v != "12.3" {
		t.Errorf("default mariadb: %q %v", v, err)
	}
	e.f.Now = func() time.Time { return time.Date(2026, 9, 1, 12, 0, 0, 0, time.UTC) }
	if v, err := e.pick(nil, "mariadb", false); err != nil || v != "11.8" {
		t.Errorf("default skips too-new: %q %v", v, err)
	}
	e.f.Now = func() time.Time { return time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC) }
	if v, err := e.pick(nil, "php", false); err != nil || v != "8.4" {
		t.Errorf("php default: %q %v", v, err)
	}
}

func TestPickPresets(t *testing.T) {
	e := newEnv(t)
	for _, tc := range []struct {
		name, product, v string
		allowEOL, ok     bool
	}{
		{"EOL preset refused", "mariadb", "10.6", false, false},
		{"EOL db refused even with allowEOL", "mariadb", "10.6", true, false},
		{"non-LTS mariadb 13.1 refused", "mariadb", "13.1", false, false},
		{"mysql 9.7 accepted", "mysql", "9.7", false, true},
		{"mysql 9.6 refused", "mysql", "9.6", false, false},
		{"unknown refused", "mariadb", "99.9", false, false},
		{"php EOL refused", "php", "8.0", false, false},
		{"php EOL allowed", "php", "8.0", true, true},
		{"php legacy refused without opt-in", "php", "5.6", false, false},
	} {
		v, err := e.pick(map[string]string{"MEOW_V": tc.v}, tc.product, tc.allowEOL)
		if (err == nil) != tc.ok {
			t.Errorf("%s: v=%q err=%v", tc.name, v, err)
		} else if tc.ok && v != tc.v {
			t.Errorf("%s: got %q", tc.name, v)
		}
	}
	_, err := e.pick(map[string]string{"MEOW_V": "8.0"}, "php", false)
	if err == nil || err.Error() != "php 8.0 reached end-of-life (2023-11-26). Set MEOW_ALLOW_EOL=1 to install it anyway." {
		t.Errorf("php EOL text: %v", err)
	}
	_, err = e.pick(map[string]string{"MEOW_V": "10.6"}, "mariadb", false)
	if err == nil || !strings.HasPrefix(err.Error(), "mariadb 10.6 is not an offered LTS release (choose from: 12.3 ") ||
		!strings.HasSuffix(err.Error(), "). Only LTS databases are supported.") {
		t.Errorf("db text: %v", err)
	}
	_, err = e.pick(map[string]string{"MEOW_V": "5.6"}, "php", false)
	if err == nil || err.Error() != "PHP 5.6 reached end-of-life; explicit legacy opt-in is required" {
		t.Errorf("php unknown text: %v", err)
	}
}

func TestPickMenuOnlyLTS(t *testing.T) {
	e := newEnv(t)
	if _, err := e.pick(nil, "mariadb", false); err != nil {
		t.Fatal(err)
	}
	out := e.out.String()
	if strings.Contains(out, "13.1") || strings.Contains(out, "12.1") {
		t.Errorf("non-LTS listed: %s", out)
	}
	if n := strings.Count(out, "LTS"); n != 3 {
		t.Errorf("LTS entries %d want 3:\n%s", n, out)
	}
}

func TestSortIsVersionNotLexical(t *testing.T) {
	e := newEnv(t)
	r, err := e.f.Load(context.Background(), "mariadb")
	if err != nil {
		t.Fatal(err)
	}
	vs := versionsOf(r)
	idx := func(v string) int {
		for i, x := range vs {
			if x == v {
				return i
			}
		}
		return -1
	}
	if idx("10.11") < 0 || idx("10.6") < 0 || idx("10.11") > idx("10.6") {
		t.Errorf("order %v", vs)
	}
}

func TestPHPIndexParsedOnce(t *testing.T) {
	e := newEnv(t)
	r, err := e.f.Load(context.Background(), "php")
	if err != nil {
		t.Fatal(err)
	}
	if n := e.idxGets.Load(); n != 1 {
		t.Errorf("index GETs %d want 1", n)
	}
	vs := versionsOf(r)
	if has(vs, "8.5") || !has(vs, "8.4") || has(vs, "7.3") {
		t.Errorf("php rows %v", vs)
	}
}

func TestHeadFollowsRedirectAndClassifies(t *testing.T) {
	e := newEnv(t)
	st := &probeState{}
	if !e.f.headOK(context.Background(), st, e.srv.URL+"/probe/x/redir") {
		t.Error("redirect not followed")
	}
	if e.f.headOK(context.Background(), st, e.srv.URL+"/probe/x/11.4") || st.transient {
		t.Error("404 must be missing, not transient")
	}
	e.sleeps.Store(0)
	// 5xx is transient (after one retry)
	e.flaky.Store(5)
	st = &probeState{}
	if e.f.headOK(context.Background(), st, e.srv.URL+"/probe/x/flaky") || !st.transient {
		t.Error("5xx must be transient")
	}
	e.srv.Close()
	st = &probeState{}
	if e.f.headOK(context.Background(), st, e.srv.URL+"/probe/x/ok") || !st.transient {
		t.Error("connection error must be transient")
	}
}

func TestFileEOLURL(t *testing.T) {
	e := newEnv(t)
	abs, _ := filepath.Abs(fixtures)
	e.f.EOLURL = "file://" + abs
	r, err := e.f.Load(context.Background(), "mariadb")
	if err != nil || r.Source != "live" || r.Rows[0].Version != "12.3" {
		t.Errorf("%v %+v", err, r.Source)
	}
}

func TestShow(t *testing.T) {
	e := newEnv(t)
	var w bytes.Buffer
	if err := e.f.Show(context.Background(), &w); err != nil {
		t.Fatal(err)
	}
	s := w.String()
	for _, want := range []string{
		"\nmariadb (source: live)\n" + "  VERSION  LTS   EOL          STATUS       RELEASED\n" +
			"  12.3     yes   2029-06-12   supported    2026-05-28\n",
		"\nmysql (source: live)\n",
		"\nphp (source: live)\n  VERSION  LTS   EOL          STATUS       RELEASED\n",
		"  8.4      -     2028-12-31   supported    2024-11-21\n",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %q in\n%s", want, s)
		}
	}
}

func TestShowColourTitle(t *testing.T) {
	e := newEnv(t)
	e.f.UI = ui.New(ui.Options{Out: e.out, Err: e.errb, Colour: true, DebugDir: "/nonexistent-meow-test"})
	var w bytes.Buffer
	if err := e.f.Show(context.Background(), &w); err != nil {
		t.Fatal(err)
	}
	want := "\n\033[1mmariadb \033[2m(source: live)\033[0m\033[0m\n"
	if !strings.Contains(w.String(), want) {
		t.Errorf("missing %q in\n%q", want, w.String())
	}
}

// cancelDoer lets the version list through and cancels the context on the
// first repository probe, as a Ctrl-C during the probe loop would.
type cancelDoer struct {
	inner  HTTPDoer
	cancel context.CancelFunc
}

func (d cancelDoer) Do(r *http.Request) (*http.Response, error) {
	if strings.Contains(r.URL.Path, "/probe/") {
		d.cancel()
		return nil, context.Canceled
	}
	return d.inner.Do(r)
}

func TestLoadCancelledDoesNotFallBack(t *testing.T) {
	e := newEnv(t)
	if _, err := e.f.Load(context.Background(), "mariadb"); err != nil { // seeds a cache
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	e.f.Refresh = true
	e.f.HTTP = cancelDoer{inner: e.f.HTTP, cancel: cancel}
	res, err := e.f.Load(ctx, "mariadb")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, result = %+v", err, res)
	}
	if len(res.Rows) != 0 {
		t.Errorf("rows returned: %v", res.Rows)
	}
}

func TestCatalogLookupDeadlineStopsRepositoryProbes(t *testing.T) {
	for _, product := range []string{"mariadb", "php"} {
		t.Run(product, func(t *testing.T) {
			requests := &timeoutDoer{}
			finder := Finder{
				HTTP:          requests,
				Distro:        fakeDistro{base: "https://repo.example.com"},
				CacheDir:      t.TempDir(),
				EOLURL:        "file://" + fixtures,
				Timeout:       time.Second,
				LookupTimeout: 25 * time.Millisecond,
			}
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			var err error
			if product == "php" {
				_, err = finder.PHPCatalog(ctx, PHPSupported)
			} else {
				_, err = finder.Load(ctx, product)
			}
			if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "repository discovery exceeded 25ms") {
				t.Fatalf("expected the catalog's deadline, got %v", err)
			}
			if calls := requests.calls.Load(); calls != 1 {
				t.Fatalf("expected one blocking repository request, got %d", calls)
			}
			if entries, err := os.ReadDir(finder.CacheDir); err != nil || len(entries) != 0 {
				t.Fatalf("timed out catalog populated the cache: %v, %v", entries, err)
			}
		})
	}
}
