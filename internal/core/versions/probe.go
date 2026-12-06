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

const probeTimeout = 20 * time.Second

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

// headOK reports whether url answers 200. Connection errors, timeouts and
// 5xx set transient so an incomplete result is never cached.
func (f *Finder) headOK(ctx context.Context, st *probeState, url string) bool {
	if url == "" {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, url, nil)
	if err != nil {
		return false
	}
	resp, err := f.HTTP.Do(req)
	if err != nil {
		st.transient = true
		return false
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	if resp.StatusCode == http.StatusOK {
		return true
	}
	if resp.StatusCode >= 500 {
		st.transient = true
	}
	return false
}

// repoOK reports whether the vendor repo has product version v.
func (f *Finder) repoOK(ctx context.Context, st *probeState, product, v string) bool {
	if product == "php" {
		if idx := f.Distro.PHPIndexURL(); idx != "" {
			if !st.phpTried {
				st.phpTried = true
				st.phpIndex = f.fetchPHPIndex(ctx, st, idx)
			}
			return st.phpIndex["php"+v+"-fpm"]
		}
	}
	return f.headOK(ctx, st, f.Distro.RepoProbeURL(product, v))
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

// get fetches url (http(s) via HTTPDoer) with the probe timeout; non-200 is an error.
func (f *Finder) get(ctx context.Context, url string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := f.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GET %s: HTTP %d", url, resp.StatusCode)
	}
	return io.ReadAll(resp.Body)
}
