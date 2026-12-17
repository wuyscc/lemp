// Package packages reads the configured APT or DNF repositories and reports
// candidates for packages managed by meow.
package packages

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"meow/internal/core/advisories"
	"meow/internal/core/distro"
	"meow/internal/core/state"
	"meow/internal/core/sys"
)

const FreshFor = 24 * time.Hour

type Update struct {
	Name      string `json:"name"`
	Installed string `json:"installed"`
	Candidate string `json:"candidate"`
}

type Status struct {
	CheckedAt  time.Time          `json:"checked_at,omitzero"`
	Updates    []Update           `json:"updates"`
	Stale      bool               `json:"stale"`
	Error      string             `json:"error,omitempty"`
	Advisories *advisories.Report `json:"advisories,omitempty"`
}

type Package struct {
	Name      string   `json:"name"`
	Version   string   `json:"version"`
	Modules   []string `json:"modules,omitempty"`
	Removable bool     `json:"removable,omitempty"`
}

type Catalog struct {
	Available []Package `json:"available"`
	Installed []Package `json:"installed"`
	Stale     bool      `json:"stale"`
	Error     string    `json:"error,omitempty"`
}

type snapshot struct {
	Status
	Catalogs map[string][]Package `json:"catalogs"`
	// System lists every upgradable package, meow-managed or not. It is nil
	// in a snapshot written before system updates were recorded.
	System    []Update                        `json:"system"`
	Installed []advisories.InstalledComponent `json:"installed,omitempty"`
	OS        sys.OSInfo                      `json:"os,omitempty"`
}

type Options struct {
	Root            string
	Runner          sys.Runner
	Env             *state.Env
	Arch            string
	AdvisoryFeedURL string
	AdvisoryClient  *http.Client
	Now             func() time.Time
}

// New constructs a Manager with consistent defaults.
func New(opts Options) Manager {
	arch := opts.Arch
	if arch == "" {
		arch = runtime.GOARCH
	}
	return Manager{
		Root:            opts.Root,
		Runner:          opts.Runner,
		Env:             opts.Env,
		Arch:            arch,
		AdvisoryFeedURL: opts.AdvisoryFeedURL,
		AdvisoryClient:  opts.AdvisoryClient,
		Now:             opts.Now,
	}
}

type Manager struct {
	Root            string
	Runner          sys.Runner
	Env             *state.Env
	Arch            string
	AdvisoryFeedURL string
	AdvisoryClient  *http.Client
	Now             func() time.Time
}

func (m Manager) now() time.Time {
	if m.Now != nil {
		return m.Now()
	}
	return time.Now().UTC()
}

func (m Manager) cachePath() string {
	return sys.NewRoot(m.Root).Path("var/cache/meow-lemp/packages.json")
}

func (m Manager) read() (snapshot, error) {
	var out snapshot
	data, err := os.ReadFile(m.cachePath())
	if err == nil {
		err = json.Unmarshal(data, &out)
	}
	if os.IsNotExist(err) {
		err = nil
	}
	if out.Updates == nil {
		out.Updates = []Update{}
	}
	out.Stale = out.Error != "" || m.now().Sub(out.CheckedAt) >= FreshFor
	return out, err
}

func (m Manager) Status() (Status, error) {
	out, err := m.read()
	return out.Status, err
}

// SystemStatus reports the cached list of every upgradable system package. A
// snapshot written before system updates were recorded reads as stale.
func (m Manager) SystemStatus() (Status, error) {
	out, err := m.read()
	return out.system(), err
}

func (s snapshot) system() Status {
	st := s.Status
	st.Updates = s.System
	if st.Updates == nil {
		st.Updates = []Update{}
		st.Stale = true
	}
	return st
}

func (m Manager) write(s snapshot) error {
	b, err := json.Marshal(s)
	if err != nil {
		return err
	}
	return sys.WriteFile(m.cachePath(), b, 0600)
}

// Refresh serializes metadata refreshes across the CLI, helper and timer.
// A failed refresh records the failure alongside the previous good snapshot.
func (m Manager) Refresh(ctx context.Context, force bool) (Status, error) {
	s, err := m.refresh(ctx, force)
	return s.Status, err
}

// RefreshSystem is Refresh reporting every upgradable system package.
func (m Manager) RefreshSystem(ctx context.Context, force bool) (Status, error) {
	s, err := m.refresh(ctx, force)
	return s.system(), err
}

func (m Manager) refresh(ctx context.Context, force bool) (snapshot, error) {
	if err := os.MkdirAll(filepath.Dir(m.cachePath()), 0755); err != nil {
		return snapshot{}, err
	}
	lock, err := os.OpenFile(m.cachePath()+".lock", os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return snapshot{}, err
	}
	defer lock.Close()
	if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		s, readErr := m.read()
		if errors.Is(err, unix.EWOULDBLOCK) && readErr == nil {
			s.Error = "A package check is already running."
			return s, nil
		}
		return s, err
	}
	previous, _ := m.read()
	if !force && !previous.Stale && previous.System != nil && len(previous.Catalogs) == len(m.Env.PHP) {
		current := true
		for _, p := range m.Env.PHP {
			if _, ok := previous.Catalogs[p.Ver]; !ok {
				current = false
			}
		}
		if current {
			return previous, nil
		}
	}
	next, err := m.collect(ctx)
	if err != nil {
		previous.Error = err.Error()
		previous.Stale = true
		return previous, m.write(previous)
	}
	return next, m.write(next)
}

func (m Manager) collect(ctx context.Context) (snapshot, error) {
	if err := m.refreshMetadata(ctx); err != nil {
		return snapshot{}, err
	}
	out := snapshot{Catalogs: make(map[string][]Package)}
	all, err := m.upgradable(ctx)
	if err != nil {
		return snapshot{}, fmt.Errorf("could not read package candidates: %w", err)
	}
	out.System = all
	out.Updates = m.lemp(all)
	for _, ver := range m.Env.PHP {
		pkgs, err := m.available(ctx, ver.Ver)
		if err != nil {
			return snapshot{}, fmt.Errorf("could not read PHP %s packages: %w", ver.Ver, err)
		}
		out.Catalogs[ver.Ver] = pkgs
	}
	out.CheckedAt = m.now()
	out.OS = m.osInfo()
	if installed, err := m.coreInstalled(ctx); err == nil {
		out.Installed = installed
	}
	candidates := make(map[string]string, len(all))
	for _, u := range all {
		candidates[u.Name] = u.Candidate
	}
	store := advisories.Store{
		Root:    m.Root,
		FeedURL: m.AdvisoryFeedURL,
		Client:  m.AdvisoryClient,
	}
	feed, _, stale, syncErr := store.Sync(ctx, false)
	report := advisories.Evaluate(feed, out.OS, out.Installed, candidates, out.CheckedAt)
	if syncErr != nil {
		report.Error = syncErr.Error()
		report.Stale = true
	} else {
		report.Stale = stale
	}
	out.Advisories = &report
	return out, nil
}

func (m Manager) osInfo() sys.OSInfo {
	if b, err := sys.NewRoot(m.Root).ReadFile("etc/os-release"); err == nil {
		if info, err := sys.ParseOSRelease(string(b)); err == nil {
			return info
		}
	}
	var info sys.OSInfo
	if m.Env != nil {
		info.Family = m.Env.Family
		parts := strings.Fields(m.Env.OS)
		if len(parts) >= 1 {
			info.ID = parts[0]
		}
		if len(parts) >= 2 {
			info.Version = parts[1]
		}
	}
	return info
}

// refreshMetadata downloads current repository metadata, failing when any
// configured repository is unavailable.
func (m Manager) refreshMetadata(ctx context.Context) error {
	name, args := "apt-get", []string{"-o", distro.AptLockTimeout, "-o", "APT::Update::Error-Mode=any", "-qq", "update"}
	if m.Env.Family == "rhel" {
		name, args = "dnf", []string{"-q", "--refresh", "--setopt=*.skip_if_unavailable=False", "makecache"}
	}
	if _, err := m.run(ctx, name, args...); err != nil {
		return fmt.Errorf("could not refresh repository metadata: %w", err)
	}
	return nil
}

func (m Manager) run(ctx context.Context, name string, args ...string) (string, error) {
	env := slices.DeleteFunc(os.Environ(), func(s string) bool { return strings.HasPrefix(s, "LC_ALL=") })
	res, err := m.Runner.Run(ctx, sys.Cmd{Name: name, Args: args, Env: append(env, "LC_ALL=C")})
	return string(res.Stdout), err
}
