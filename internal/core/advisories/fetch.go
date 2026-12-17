package advisories

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"meow/internal/core/sys"
)

const (
	cacheRelPath = "var/cache/meow-lemp/advisories.json"
	maxFeedBytes = 32 << 20 // 32 MiB safety cap for advisory feed JSON
)

// Store manages local caching and HTTP ETag synchronization of the advisory feed.
type Store struct {
	Root    string
	FeedURL string
	Client  *http.Client
}

func (s Store) cachePath() string {
	return sys.NewRoot(s.Root).Path(cacheRelPath)
}

func (s Store) etagPath() string {
	return s.cachePath() + ".etag"
}

func (s Store) feedURL() string {
	if s.FeedURL != "" {
		return s.FeedURL
	}
	return DefaultFeedURL
}

func (s Store) httpClient() *http.Client {
	if s.Client != nil {
		return s.Client
	}
	return &http.Client{Timeout: 30 * time.Second}
}

// Load reads the cached advisory feed from disk without performing network I/O.
// When the cache file does not exist, Load returns an empty Feed, zero time,
// stale=true, and a nil error.
func (s Store) Load() (Feed, time.Time, bool, error) {
	path := s.cachePath()
	info, err := os.Stat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return Feed{}, time.Time{}, true, nil
		}
		return Feed{}, time.Time{}, true, err
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return Feed{}, time.Time{}, true, nil
		}
		return Feed{}, time.Time{}, true, err
	}

	feed, err := decodeFeed(raw)
	if err != nil {
		return Feed{}, info.ModTime(), true, err
	}

	stale := time.Since(info.ModTime()) >= FreshFor
	return feed, info.ModTime(), stale, nil
}

// Sync returns the cached advisory feed if it is fresher than FreshFor (unless
// force is true), or fetches an updated feed via HTTP GET with If-None-Match.
// On network, HTTP, or decode errors, Sync falls back to any valid cached feed
// with stale=true alongside the error.
func (s Store) Sync(ctx context.Context, force bool) (Feed, time.Time, bool, error) {
	cachedFeed, cachedModTime, cachedStale, loadErr := s.Load()
	hasCached := loadErr == nil && !cachedModTime.IsZero()

	if !force && hasCached && !cachedStale {
		return cachedFeed, cachedModTime, false, nil
	}

	fallback := func(err error) (Feed, time.Time, bool, error) {
		if hasCached {
			return cachedFeed, cachedModTime, true, err
		}
		return Feed{}, time.Time{}, true, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.feedURL(), nil)
	if err != nil {
		return fallback(err)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "meow-lemp")

	if hasCached {
		if etagBytes, err := os.ReadFile(s.etagPath()); err == nil {
			if etag := strings.TrimSpace(string(etagBytes)); etag != "" {
				req.Header.Set("If-None-Match", etag)
			}
		}
	}

	res, err := s.httpClient().Do(req)
	if err != nil {
		return fallback(err)
	}
	defer res.Body.Close()

	switch res.StatusCode {
	case http.StatusNotModified:
		if !hasCached {
			return fallback(errors.New("advisory feed returned 304 Not Modified without a cached feed"))
		}
		now := time.Now()
		if err := os.Chtimes(s.cachePath(), now, now); err != nil {
			return fallback(fmt.Errorf("updating advisory cache timestamp: %w", err))
		}
		if etag := strings.TrimSpace(res.Header.Get("ETag")); etag != "" {
			_ = sys.WriteFile(s.etagPath(), []byte(etag), 0o600)
		}
		if info, err := os.Stat(s.cachePath()); err == nil {
			now = info.ModTime()
		}
		return cachedFeed, now, false, nil

	case http.StatusOK:
		raw, err := io.ReadAll(io.LimitReader(res.Body, maxFeedBytes+1))
		if err != nil {
			return fallback(fmt.Errorf("reading advisory feed: %w", err))
		}
		if len(raw) > maxFeedBytes {
			return fallback(fmt.Errorf("advisory feed exceeds %d bytes", maxFeedBytes))
		}
		feed, err := decodeFeed(raw)
		if err != nil {
			return fallback(err)
		}

		cachePath := s.cachePath()
		if err := os.MkdirAll(filepath.Dir(cachePath), 0o755); err != nil {
			return fallback(fmt.Errorf("creating advisory cache directory: %w", err))
		}
		if err := sys.WriteFile(cachePath, raw, 0o600); err != nil {
			return fallback(fmt.Errorf("writing advisory cache: %w", err))
		}
		if etag := strings.TrimSpace(res.Header.Get("ETag")); etag != "" {
			if err := sys.WriteFile(s.etagPath(), []byte(etag), 0o600); err != nil {
				return fallback(fmt.Errorf("writing advisory etag: %w", err))
			}
		} else {
			_ = os.Remove(s.etagPath())
		}

		modTime := time.Now()
		if info, err := os.Stat(cachePath); err == nil {
			modTime = info.ModTime()
		}
		return feed, modTime, false, nil

	default:
		return fallback(fmt.Errorf("advisory feed request returned %s", res.Status))
	}
}

func decodeFeed(raw []byte) (Feed, error) {
	var feed Feed
	if err := json.Unmarshal(raw, &feed); err != nil {
		return Feed{}, fmt.Errorf("decoding advisory feed: %w", err)
	}
	if feed.SchemaVersion != SchemaVersion {
		return Feed{}, fmt.Errorf("unsupported advisory schema version %d (expected %d)", feed.SchemaVersion, SchemaVersion)
	}
	return feed, nil
}
