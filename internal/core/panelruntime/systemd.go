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

// Systemd manages the units used by both panel setup and release installation.
type Systemd struct {
	Root   sys.Root
	Dir    string
	Runner sys.Runner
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
		if err := s.run(ctx, "try-restart", hostdb.DatabaseService); err != nil {
			return err
		}
	} else if !os.IsNotExist(err) {
		return err
	}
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
	return waitReady(ctx, healthURL)
}

func waitReady(ctx context.Context, url string) error {
	client := &http.Client{
		Transport:     &http.Transport{},
		Timeout:       time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	defer client.CloseIdleConnections()
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	for {
		err := checkHealth(ctx, client, url)
		if err == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("panel did not become ready: %w (%v). Check journalctl -u meow-panel.service -u meow-db.service -u meow-helper.service", ctx.Err(), err)
		case <-ticker.C:
		}
	}
}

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
