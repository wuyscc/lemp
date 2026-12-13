// Package panelruntime installs the panel's systemd units and verifies startup.
package panelruntime

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"meow/internal/core/hostdb"
	"meow/internal/core/render"
	"meow/internal/core/sys"
	"meow/templates"
)

const (
	helperUnit = "meow-helper"
	panelUnit  = "meow-panel"
	healthURL  = "http://127.0.0.1:8443/api/v1/health"
)

// readyReportEvery is how often a slow readiness wait reports the time waited; tests shorten it.
var readyReportEvery = 2 * time.Second

// Systemd manages the units used by both panel setup and release installation.
type Systemd struct {
	Root   sys.Root
	Dir    string
	Runner sys.Runner
	// Progress, when set, gets a line for each restart step and, while the
	// panel is not ready yet, the seconds waited so far.
	Progress func(format string, a ...any)
}

func (s Systemd) progress(format string, a ...any) {
	if s.Progress != nil {
		s.Progress(format, a...)
	}
}

// Stale reports whether an installed panel or helper unit differs from the
// unit this binary renders. A release is finalized by the binary being
// replaced, so its units come from the old binary's templates; the new
// binary uses Stale to catch up.
func (s Systemd) Stale(bin string) (bool, error) {
	vars := map[string]string{"BIN": bin}
	for _, unit := range []string{helperUnit + ".service", panelUnit + ".service"} {
		want, err := render.FS(templates.FS, "panel/"+unit, vars)
		if err != nil {
			return false, err
		}
		have, err := os.ReadFile(filepath.Join(s.Dir, unit))
		if err != nil {
			return false, err
		}
		if string(have) != want {
			return true, nil
		}
	}
	return false, nil
}

// Configure writes the unit files and reloads systemd before activation.
func (s Systemd) Configure(ctx context.Context, bin string) error {
	if err := os.MkdirAll(s.Dir, 0o755); err != nil {
		return err
	}
	vars := map[string]string{"BIN": bin}
	for _, unit := range []string{helperUnit + ".service", panelUnit + ".service"} {
		body, err := render.FS(templates.FS, "panel/"+unit, vars)
		if err != nil {
			return err
		}
		if err := sys.WriteFile(filepath.Join(s.Dir, unit), []byte(body), 0o644); err != nil {
			return err
		}
	}
	return s.run(ctx, "daemon-reload")
}

// Enable starts the dependencies and panel, and restarts units that were already running.
func (s Systemd) Enable(ctx context.Context) error {
	helperActive := s.run(ctx, "is-active", "--quiet", helperUnit) == nil
	panelActive := s.run(ctx, "is-active", "--quiet", panelUnit) == nil
	if err := s.run(ctx, "enable", "--now", helperUnit); err != nil {
		return err
	}
	if helperActive {
		if err := s.run(ctx, "restart", helperUnit); err != nil {
			return err
		}
	}
	if err := s.run(ctx, "enable", "--now", panelUnit); err != nil {
		return err
	}
	if panelActive {
		return s.restart(ctx, panelUnit)
	}
	return s.ready(ctx)
}

// Restart reloads the panel executables after a release installation and verifies startup.
func (s Systemd) Restart(ctx context.Context) error {
	return s.restart(ctx, helperUnit, panelUnit)
}

func (s Systemd) restart(ctx context.Context, units ...string) error {
	if _, err := os.Stat(filepath.Join(s.Dir, hostdb.DatabaseService)); err == nil {
		s.progress("Restarting the panel database (%s)", hostdb.DatabaseService)
		if err := s.run(ctx, "try-restart", hostdb.DatabaseService); err != nil {
			return err
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	s.progress("Restarting %s", strings.Join(units, " and "))
	if err := s.run(ctx, append([]string{"restart"}, units...)...); err != nil {
		return err
	}
	return s.ready(ctx)
}

func (s Systemd) run(ctx context.Context, args ...string) error {
	cmd := sys.Cmd{Name: "systemctl", Args: args}
	if _, err := s.Runner.Run(ctx, cmd); err != nil {
		return fmt.Errorf("%s: %w", cmd, err)
	}
	return nil
}

func (s Systemd) ready(ctx context.Context) error {
	// Staged unit files do not describe the panel currently listening on this host.
	if !s.Root.IsHost() {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	s.progress("Waiting for the panel to answer its health check")
	return waitReady(ctx, healthURL, s.progress)
}

// waitReady polls url until the panel reports healthy. progress, when not
// nil, hears every readyReportEvery how long the wait has lasted, and the
// total once the panel is ready after such a report.
func waitReady(ctx context.Context, url string, progress func(format string, a ...any)) error {
	client := &http.Client{
		Transport:     &http.Transport{},
		Timeout:       time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	defer client.CloseIdleConnections()
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	start := time.Now()
	nextReport := start.Add(readyReportEvery)
	reported := false
	for {
		err := checkHealth(ctx, client, url)
		if err == nil {
			if reported {
				progress("Panel ready after %ds", seconds(time.Since(start)))
			}
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("panel did not become ready after %ds: %w (%v). Check journalctl -u meow-panel.service -u meow-db.service -u meow-helper.service", seconds(time.Since(start)), ctx.Err(), err)
		case now := <-ticker.C:
			if progress != nil && !now.Before(nextReport) {
				progress("Still waiting for the panel (%ds)", seconds(now.Sub(start)))
				nextReport = nextReport.Add(readyReportEvery)
				reported = true
			}
		}
	}
}

func seconds(d time.Duration) int { return int(d.Round(time.Second) / time.Second) }

func checkHealth(ctx context.Context, client *http.Client, url string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	res, err := client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("panel health check returned HTTP %d", res.StatusCode)
	}
	var health struct {
		Data struct{ Status string }
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 4096)).Decode(&health); err != nil || health.Data.Status != "ok" {
		return fmt.Errorf("unexpected response from the panel health check")
	}
	return nil
}
