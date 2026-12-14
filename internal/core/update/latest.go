package update

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
)

// DefaultAPIBaseURL is the GitHub API endpoint for tagged releases of meow.
const DefaultAPIBaseURL = "https://api.github.com/repos/wuyscc/lemp/releases/tags"

const maxReleaseNotesBytes = 256 << 10 // 256 KiB safety cap for release notes JSON

var stableReleaseTag = regexp.MustCompile(`^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`)

// LatestRelease resolves the official stable release from the full edition's
// checksum URL. It only reads release metadata.
func LatestRelease(ctx context.Context, client HTTPDoer, arch string) (string, error) {
	asset, err := AssetName(EditionFull, arch)
	if err != nil {
		return "", err
	}
	base := ReleaseURL("", "")
	release, err := checkRelease(ctx, client, base, asset, "")
	if err != nil {
		return "", err
	}
	if release.downloadBase == base || !stableReleaseTag.MatchString(release.version) {
		return "", fmt.Errorf("could not identify the latest stable release")
	}
	return release.version, nil
}

// IsStableRelease reports whether version is a published release tag such as
// v1.2.3, rather than a development or modified build.
func IsStableRelease(version string) bool {
	return stableReleaseTag.MatchString(version)
}

// ReleaseNotes fetches the markdown release notes body for a stable release tag
// from GitHub Releases.
func ReleaseNotes(ctx context.Context, client HTTPDoer, tag string) (string, error) {
	return releaseNotesFrom(ctx, client, DefaultAPIBaseURL, tag)
}

func releaseNotesFrom(ctx context.Context, client HTTPDoer, apiBase, tag string) (string, error) {
	if !IsStableRelease(tag) {
		return "", fmt.Errorf("invalid release tag %q", tag)
	}
	if client == nil {
		client = http.DefaultClient
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(apiBase, "/")+"/"+tag, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "meow-lemp")
	res, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return "", fmt.Errorf("release notes request returned %s", res.Status)
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, maxReleaseNotesBytes))
	if err != nil {
		return "", err
	}
	var payload struct {
		Body string `json:"body"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return "", fmt.Errorf("decoding release notes: %w", err)
	}
	return strings.TrimSpace(payload.Body), nil
}

// CompareStableReleases compares numeric release tags. Development builds do
// not have a position in the release sequence.
func CompareStableReleases(current, latest string) (int, bool) {
	a := stableReleaseTag.FindStringSubmatch(current)
	b := stableReleaseTag.FindStringSubmatch(latest)
	if a == nil || b == nil {
		return 0, false
	}
	for i := 1; i <= 3; i++ {
		if order := cmp.Compare(len(a[i]), len(b[i])); order != 0 {
			return order, true
		}
		if order := strings.Compare(a[i], b[i]); order != 0 {
			return order, true
		}
	}
	return 0, true
}
