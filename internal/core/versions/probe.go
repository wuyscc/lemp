package versions

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"net/http"
	"time"
)

const (
	probeTimeout = 20 * time.Second
	retryDelay   = 2 * time.Second
)

// HTTPDoer is the only way this package touches the network. The client
// must follow redirects (like curl -L).
type HTTPDoer interface {
	Do(*http.Request) (*http.Response, error)
}

// probeState is per Load: the transient flag and the lazily fetched PHP index.
type probeState struct {
	transient bool
	phpIndex  map[string]bool
	phpTried  bool
}

// headOnce probes url once. transient: connection error, timeout or 5xx.
func (f *Finder) headOnce(ctx context.Context, url string) (ok, transient bool) {
	ctx, cancel := context.WithTimeout(ctx, f.timeout())
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, url, nil)
	if err != nil {
		return false, false
	}
	resp, err := f.HTTP.Do(req)
	if err != nil {
		return false, true
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode == http.StatusOK, resp.StatusCode >= 500
}

// headOK reports whether url answers 200. A transient outcome (connection
// error, timeout, 5xx) is retried once; if it persists it sets st.transient
// so an incomplete result is never cached.
func (f *Finder) headOK(ctx context.Context, st *probeState, url string) bool {
	if url == "" {
		return false
	}
	ok, tr := f.headOnce(ctx, url)
	if tr {
		if f.sleep(ctx) == nil {
			ok, tr = f.headOnce(ctx, url)
		}
		if tr {
			st.transient = true
		}
	}
	return ok
}

func (f *Finder) timeout() time.Duration {
	if f.Timeout <= 0 {
		return probeTimeout
	}
	return f.Timeout
}

func (f *Finder) sleep(ctx context.Context) error {
	if f.Sleep != nil {
		return f.Sleep(ctx, retryDelay)
	}
	t := time.NewTimer(retryDelay)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// repoOK reports whether the vendor repo has product version v.
func (f *Finder) repoOK(ctx context.Context, st *probeState, product, v string) bool {
	if product == "php" {
		if idx := f.Distro.PHPIndexURL(); idx != "" {
			f.phpIndex(ctx, st, idx)
			return st.phpIndex["php"+v+"-fpm"]
		}
	}
	return f.headOK(ctx, st, f.Distro.RepoProbeURL(product, v))
}

func (f *Finder) phpIndex(ctx context.Context, st *probeState, url string) map[string]bool {
	if !st.phpTried {
		st.phpTried = true
		st.phpIndex = f.fetchPHPIndex(ctx, st, url)
	}
	return st.phpIndex
}

// fetchPHPIndex downloads and gunzips the Packages.gz once and returns the
// set of package names. A failure is transient and yields an empty set.
func (f *Finder) fetchPHPIndex(ctx context.Context, st *probeState, url string) map[string]bool {
	pkgs := map[string]bool{}
	body, err := f.get(ctx, url)
	if err != nil {
		st.transient = true
		return pkgs
	}
	zr, err := gzip.NewReader(bytes.NewReader(body))
	if err != nil {
		st.transient = true
		return pkgs
	}
	sc := bufio.NewScanner(zr)
	sc.Buffer(make([]byte, 1<<20), 16<<20)
	const pre = "Package: "
	for sc.Scan() {
		if line := sc.Text(); len(line) > len(pre) && line[:len(pre)] == pre {
			pkgs[line[len(pre):]] = true
		}
	}
	if sc.Err() != nil {
		st.transient = true
	}
	return pkgs
}

// getOnce fetches url once; transient is true for network errors and 5xx.
func (f *Finder) getOnce(ctx context.Context, url string) (body []byte, transient bool, err error) {
	ctx, cancel := context.WithTimeout(ctx, f.timeout())
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, false, err
	}
	resp, err := f.HTTP.Do(req)
	if err != nil {
		return nil, true, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, resp.StatusCode >= 500, fmt.Errorf("GET %s: HTTP %d", url, resp.StatusCode)
	}
	body, err = io.ReadAll(resp.Body)
	return body, err != nil, err
}

// get fetches url via HTTPDoer, retrying once on a transient failure.
func (f *Finder) get(ctx context.Context, url string) ([]byte, error) {
	body, tr, err := f.getOnce(ctx, url)
	if err != nil && tr && f.sleep(ctx) == nil {
		body, _, err = f.getOnce(ctx, url)
	}
	return body, err
}
