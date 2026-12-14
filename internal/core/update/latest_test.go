package update

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
)

type releaseTransport func(*http.Request) (*http.Response, error)

func (f releaseTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestLatestReleaseUsesChecksumRedirect(t *testing.T) {
	const asset = "meowlemp-linux-arm64.tar.gz.sha256"
	const tag = "v0.10.0"
	const taggedPath = "/wuyscc/lemp/releases/download/" + tag + "/" + asset
	client := &http.Client{Transport: releaseTransport(func(r *http.Request) (*http.Response, error) {
		res := &http.Response{Request: r, Header: make(http.Header), Body: http.NoBody}
		switch r.URL.Path {
		case "/wuyscc/lemp/releases/latest/download/" + asset:
			res.StatusCode = http.StatusFound
			res.Header.Set("Location", taggedPath)
		case taggedPath:
			res.StatusCode = http.StatusFound
			res.Header.Set("Location", "https://release-assets.githubusercontent.com/cache/releases/download/v9.9.9/"+asset)
		case "/cache/releases/download/v9.9.9/" + asset:
			res.StatusCode = http.StatusOK
			res.Body = io.NopCloser(strings.NewReader(strings.Repeat("f", 64) + "  " + asset))
		default:
			t.Errorf("unexpected release request %s", r.URL)
			res.StatusCode = http.StatusNotFound
		}
		return res, nil
	})}
	got, err := LatestRelease(context.Background(), client, "arm64")
	if err != nil || got != tag {
		t.Fatalf("latest = %q, %v", got, err)
	}
}

func TestLatestReleaseRequiresOfficialStableArchive(t *testing.T) {
	const asset = "meowlemp-linux-amd64.tar.gz.sha256"
	for _, test := range []struct {
		name     string
		location string
	}{
		{"unrelated host", "https://mirror.example/wuyscc/lemp/releases/download/v1.2.3/" + asset},
		{"unrelated repository", "/other/project/releases/download/v1.2.3/" + asset},
		{"wrong asset", "/wuyscc/lemp/releases/download/v1.2.3/meowlemp-cli-linux-amd64.tar.gz.sha256"},
		{"prerelease", "/wuyscc/lemp/releases/download/v1.2.3-rc.1/" + asset},
	} {
		t.Run(test.name, func(t *testing.T) {
			client := &http.Client{Transport: releaseTransport(func(r *http.Request) (*http.Response, error) {
				if strings.Contains(r.URL.Path, "/releases/latest/download/") {
					return &http.Response{
						StatusCode: http.StatusFound, Header: http.Header{"Location": {test.location}},
						Body: http.NoBody, Request: r,
					}, nil
				}
				return &http.Response{
					StatusCode: http.StatusOK, Header: make(http.Header),
					Body: io.NopCloser(strings.NewReader(strings.Repeat("f", 64))), Request: r,
				}, nil
			})}
			if got, err := LatestRelease(context.Background(), client, "amd64"); err == nil {
				t.Fatalf("LatestRelease = %q, want an error", got)
			}
		})
	}
}

func TestCompareStableReleases(t *testing.T) {
	for _, test := range []struct {
		current, latest string
		order           int
		comparable      bool
	}{
		{"v0.9.0", "v0.10.0", -1, true},
		{"v0.10.0", "v0.10.0", 0, true},
		{"v1.0.0", "v0.10.0", 1, true},
		{"dev", "v0.10.0", 0, false},
		{"v0.10.0-1-gabcdef0", "v0.10.0", 0, false},
	} {
		t.Run(test.current, func(t *testing.T) {
			order, comparable := CompareStableReleases(test.current, test.latest)
			if order != test.order || comparable != test.comparable {
				t.Fatalf("comparison = %d, %t, want %d, %t", order, comparable, test.order, test.comparable)
			}
		})
	}
}

func TestReleaseNotes(t *testing.T) {
	t.Run("fetches and trims markdown body", func(t *testing.T) {
		client := &http.Client{Transport: releaseTransport(func(r *http.Request) (*http.Response, error) {
			if r.URL.String() != DefaultAPIBaseURL+"/v0.16.0" {
				t.Fatalf("unexpected url %s", r.URL)
			}
			if got := r.Header.Get("Accept"); got != "application/vnd.github+json" {
				t.Fatalf("Accept = %q", got)
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     make(http.Header),
				Body:       io.NopCloser(strings.NewReader(`{"body":"## Features\n- Panel self-update\n"}`)),
				Request:    r,
			}, nil
		})}
		got, err := ReleaseNotes(context.Background(), client, "v0.16.0")
		if err != nil {
			t.Fatalf("ReleaseNotes: %v", err)
		}
		if got != "## Features\n- Panel self-update" {
			t.Fatalf("notes = %q", got)
		}
	})

	t.Run("rejects non-stable tag", func(t *testing.T) {
		if _, err := ReleaseNotes(context.Background(), nil, "dev"); err == nil {
			t.Fatal("expected error for non-stable tag")
		}
	})

	t.Run("rejects non-200 status", func(t *testing.T) {
		client := &http.Client{Transport: releaseTransport(func(r *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusNotFound,
				Status:     "404 Not Found",
				Header:     make(http.Header),
				Body:       http.NoBody,
				Request:    r,
			}, nil
		})}
		if _, err := ReleaseNotes(context.Background(), client, "v0.16.0"); err == nil {
			t.Fatal("expected error for 404")
		}
	})

	t.Run("rejects invalid JSON", func(t *testing.T) {
		client := &http.Client{Transport: releaseTransport(func(r *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     make(http.Header),
				Body:       io.NopCloser(strings.NewReader(`{bad`)),
				Request:    r,
			}, nil
		})}
		if _, err := ReleaseNotes(context.Background(), client, "v0.16.0"); err == nil {
			t.Fatal("expected error for invalid JSON")
		}
	})
}
