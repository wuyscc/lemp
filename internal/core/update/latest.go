package update

import (
	"cmp"
	"context"
	"fmt"
	"regexp"
	"strings"
)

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
