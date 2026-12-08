package update

import (
	"context"
	"net/http"
	"testing"
)

type unexpectedReleaseRequest struct{ t *testing.T }

func (c unexpectedReleaseRequest) Do(req *http.Request) (*http.Response, error) {
	c.t.Fatalf("invalid release input attempted HTTP: %s", req.URL)
	return nil, nil
}

func TestFetchReleaseRejectsInvalidNamesBeforeStaging(t *testing.T) {
	for _, tc := range []struct{ asset, binary string }{
		{"../release.tar.gz", "meow"},
		{"release.tar.gz?alt", "meow"},
		{"release.tar.gz", "../meow"},
		{"release.tar.gz", "."},
	} {
		if _, err := FetchRelease(context.Background(), unexpectedReleaseRequest{t},
			"https://not-contacted.example", tc.asset, []string{tc.binary}, nil); err == nil {
			t.Fatalf("accepted asset %q and binary %q", tc.asset, tc.binary)
		}
	}
}
