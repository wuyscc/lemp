//lint:file-ignore ST1005 error texts match the bash oracle (init/lib/update.sh)

package update

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
)

const maxChecksumBytes = 4096

var releaseTagPaths = []*regexp.Regexp{
	regexp.MustCompile(`/releases/download/([^/]+)(?:/|$)`),
	regexp.MustCompile(`/releases/([^/]+)/downloads(?:/|$)`),
}

type checkedRelease struct {
	asset        string
	downloadBase string
	sha256       string
	version      string
}

// checkRelease resolves an archive and its checksum together. An explicit ref
// identifies the requested CLI version. Otherwise, the best evidence for a
// version is a tagged checksum URL from the same repository and archive.
func checkRelease(ctx context.Context, client HTTPDoer, base, asset, ref string) (checkedRelease, error) {
	checksumURL := base + "/" + asset + ".sha256"
	sum, request, err := fetchChecksum(ctx, defaultHTTPClient(client), checksumURL)
	if err != nil {
		return checkedRelease{}, fmt.Errorf("Cannot reach %s: %w", base, err)
	}
	if sum == "" {
		return checkedRelease{}, fmt.Errorf("empty checksum from %s", checksumURL)
	}

	ref = strings.Trim(strings.TrimSpace(ref), "/")
	if ref == "latest" {
		ref = ""
	}
	release := checkedRelease{asset: asset, downloadBase: base, sha256: sum, version: ref}
	for req := request; req != nil; {
		if req.URL != nil {
			if tag := releaseTag(req.URL.EscapedPath()); tag != "" {
				if release.version == "" {
					release.version = tag
				}
				if pinned := pinnedDownloadBase(base, asset, req.URL); pinned != "" {
					release.downloadBase = pinned
					if ref == "" {
						release.version = tag
					}
					break
				}
			}
		}
		if req.Response == nil {
			break
		}
		req = req.Response.Request
	}
	return release, nil
}

func releaseTag(path string) string {
	for _, pattern := range releaseTagPaths {
		if m := pattern.FindStringSubmatch(path); len(m) == 2 && m[1] != "permalink" {
			return m[1]
		}
	}
	return ""
}

// A mirror can redirect its checksum and archive independently. Pin only when
// the sidecar has a tagged sibling archive in the original release repository.
func pinnedDownloadBase(base, asset string, resolved *url.URL) string {
	source, err := url.Parse(base)
	if err != nil || resolved.Scheme != source.Scheme || resolved.Host != source.Host ||
		resolved.RawQuery != "" || resolved.ForceQuery || resolved.Fragment != "" {
		return ""
	}
	sourcePath, ok := strings.CutSuffix(source.EscapedPath(), "/latest/download")
	if !ok {
		sourcePath, ok = strings.CutSuffix(source.EscapedPath(), "/permalink/downloads")
	}
	if !ok || !strings.HasSuffix(sourcePath, "/releases") {
		return ""
	}
	suffix := "/" + asset + ".sha256"
	tagged, ok := strings.CutSuffix(resolved.EscapedPath(), suffix)
	if !ok {
		return ""
	}
	for _, pattern := range releaseTagPaths {
		if match := pattern.FindStringIndex(tagged); match != nil &&
			match[1] == len(tagged) && tagged[:match[0]]+"/releases" == sourcePath {
			return strings.TrimSuffix(resolved.String(), suffix)
		}
	}
	return ""
}

func fetchChecksum(ctx context.Context, client HTTPDoer, sidecarURL string) (sum string, request *http.Request, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, sidecarURL, nil)
	if err != nil {
		return "", nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", nil, fmt.Errorf("HTTP %d fetching %s", resp.StatusCode, sidecarURL)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxChecksumBytes))
	if err != nil {
		return "", nil, err
	}
	if fields := strings.Fields(string(b)); len(fields) > 0 {
		sum = fields[0]
	}
	return sum, resp.Request, nil
}
