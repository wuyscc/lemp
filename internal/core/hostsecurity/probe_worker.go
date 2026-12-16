package hostsecurity

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"slices"
	"time"
)

func (m Manager) ConfigureProbeMonitor(ctx context.Context, cfg ProbeMonitorConfig) (ProbeMonitorStatus, error) {
	if err := normalizeProbeConfig(&cfg); err != nil {
		return ProbeMonitorStatus{}, err
	}
	ctx, release, err := m.probeLock(ctx)
	if err != nil {
		return ProbeMonitorStatus{}, err
	}
	defer release()
	s, err := m.loadProbeMonitor()
	if err != nil {
		return ProbeMonitorStatus{}, err
	}
	if s.Proxy && cfg.Mode == "active" {
		return ProbeMonitorStatus{}, validationError("proxy mode supports report-only monitoring")
	}
	previous := s
	s.Blocks = slices.Clone(s.Blocks)
	s.setConfig(cfg, time.Now().UTC())
	if err := m.configureProbeRuntime(ctx, &previous, &s); err != nil {
		return ProbeMonitorStatus{}, err
	}
	return s.page(0), nil
}

func (m Manager) configureProbeRuntime(ctx context.Context, previous, next *probeMonitorState) error {
	wasEnabled, enabled := previous.Config.Mode != "off", next.Config.Mode != "off"
	if enabled {
		if err := m.prepareProbeTimer(ctx); err != nil {
			return err
		}
	} else if wasEnabled {
		if _, err := m.owned("/etc/systemd/system/" + probeTimer); err != nil {
			return err
		}
	}
	if enabled || wasEnabled {
		if err := m.setProbeTimer(ctx, enabled); err != nil {
			if wasEnabled != enabled {
				err = errors.Join(err, m.setProbeTimer(context.WithoutCancel(ctx), wasEnabled))
			}
			return err
		}
	}
	err := m.commitProbeMonitor(ctx, previous, next)
	if err != nil && wasEnabled != enabled {
		err = errors.Join(err, m.setProbeTimer(context.WithoutCancel(ctx), wasEnabled))
	}
	return err
}

func (m Manager) setProbeTimer(ctx context.Context, enabled bool) error {
	action := "disable"
	if enabled {
		action = "enable"
	}
	_, err := m.run(ctx, "systemctl", action, "--now", probeTimer)
	return err
}

// Settings changes take effect only when Nginx and the saved settings agree.
// The caller holds the probe lock. Keep the config lock across undo as well.
func (m Manager) commitProbeMonitor(ctx context.Context, previous, next *probeMonitorState) error {
	ctx, unlock, err := m.lock(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	if err := m.applyProbeNginx(ctx, next); err != nil {
		return err
	}
	next.Error = ""
	if err := m.saveProbeMonitor(*next); err != nil {
		return errors.Join(err, m.applyProbeNginx(context.WithoutCancel(ctx), previous))
	}
	return nil
}

// Save actions and observations before applying Nginx so a later pass can
// resume from the saved cursor and retry the same desired blocks.
func (m Manager) reconcileProbeMonitor(ctx context.Context, s *probeMonitorState, observationError string) error {
	s.Error = observationError
	if err := m.saveProbeMonitor(*s); err != nil {
		return err
	}
	coveredBefore := s.Uncovered
	applyErr := m.applyProbeNginx(ctx, s)
	if applyErr != nil {
		s.Error = "Nginx did not apply the updated probe configuration. Meow will retry."
	}
	if s.Error != observationError || !slices.Equal(coveredBefore, s.Uncovered) {
		return errors.Join(applyErr, m.saveProbeMonitor(*s))
	}
	return applyErr
}

func (m Manager) prepareProbeTimer(ctx context.Context) error {
	bin, err := m.clamBinary()
	if err != nil {
		return err
	}
	service := managed + fmt.Sprintf(`[Unit]
Description=Meow passive probe monitoring
After=nginx.service

[Service]
Type=oneshot
ExecStart=%s security probe-monitor-run
TimeoutStartSec=90
Nice=10
MemoryMax=256M
UMask=0077
NoNewPrivileges=yes
PrivateTmp=yes
ProtectHome=yes
ProtectSystem=strict
ProtectKernelTunables=yes
ProtectKernelModules=yes
ProtectControlGroups=yes
ReadWritePaths=/var/lib/lemp /etc/nginx /meow /var/log/nginx -/run/nginx.pid
`, bin)
	timer := managed + `[Unit]
Description=Process Meow passive probe observations

[Timer]
OnBootSec=15s
OnUnitInactiveSec=30s
AccuracySec=5s

[Install]
WantedBy=timers.target
`
	for _, unit := range []struct{ name, data string }{{probeService, service}, {probeTimer, timer}} {
		path := "/etc/systemd/system/" + unit.name
		if _, err := m.owned(path); err != nil {
			return err
		}
		if err := m.write(path, []byte(unit.data), 0644); err != nil {
			return err
		}
	}
	rotation := managed + `/var/log/nginx/meow-probes/access.log {
    daily
    rotate 2
    maxsize 32M
    compress
    delaycompress
    missingok
    notifempty
    create 0600 root root
    postrotate
        [ ! -f /run/nginx.pid ] || kill -USR1 "$(cat /run/nginx.pid)"
    endscript
}
`
	if _, err := m.owned("/etc/logrotate.d/meow-probes"); err != nil {
		return err
	}
	if err := m.write("/etc/logrotate.d/meow-probes", []byte(rotation), 0644); err != nil {
		return err
	}
	if _, err := m.run(ctx, "systemctl", "daemon-reload"); err != nil {
		return err
	}
	return nil
}

func (m Manager) HandleProbeFinding(ctx context.Context, args ProbeFindingAction) (ProbeMonitorStatus, error) {
	ctx, release, err := m.probeLock(ctx)
	if err != nil {
		return ProbeMonitorStatus{}, err
	}
	defer release()
	s, err := m.loadProbeMonitor()
	if err != nil {
		return ProbeMonitorStatus{}, err
	}
	now := time.Now().UTC()
	s.prune(now)
	i := slices.IndexFunc(s.Findings, func(f ProbeFinding) bool { return f.ID == args.ID })
	if i < 0 {
		return ProbeMonitorStatus{}, notFoundError("probe finding not found", os.ErrNotExist)
	}
	f := &s.Findings[i]
	ip, err := netip.ParseAddr(f.Address)
	if err != nil {
		return ProbeMonitorStatus{}, err
	}
	switch args.Action {
	case "dismiss":
		f.Dismissed = true
		delete(s.Hits, ip.String())
	case "block":
		if s.Config.Mode != "active" || !s.blockable(ip) {
			return ProbeMonitorStatus{}, validationError("this address cannot be blocked in the current mode")
		}
		if len(s.Blocks) >= maxProbeBlocks {
			return ProbeMonitorStatus{}, validationError("the active block limit has been reached")
		}
		s.block(ip, now)
	case "unblock":
		s.Blocks = slices.DeleteFunc(s.Blocks, func(b ProbeBlock) bool { return b.Address == ip.String() })
		delete(s.Hits, ip.String())
	default:
		return ProbeMonitorStatus{}, validationError("invalid finding action")
	}
	if args.Action == "dismiss" {
		if err := m.saveProbeMonitor(s); err != nil {
			return ProbeMonitorStatus{}, err
		}
	} else if err := m.reconcileProbeMonitor(ctx, &s, ""); err != nil {
		return s.page(0), err
	}
	return s.page(0), nil
}

func (m Manager) RunProbeMonitor(ctx context.Context) error {
	s, err := m.loadProbeMonitor()
	if err != nil {
		return err
	}
	if s.Config.Mode == "off" {
		return nil
	}
	now := time.Now().UTC()
	var feeds []probeFeed
	var feedErr error
	if s.Config.Reputation {
		feeds, feedErr = m.refreshProbeFeeds(ctx, now)
	}
	ctx, release, err := m.probeLock(ctx)
	if err != nil {
		return err
	}
	defer release()
	s, err = m.loadProbeMonitor()
	if err != nil {
		return err
	}
	if s.Config.Mode == "off" {
		return nil
	}
	if !s.Config.Reputation {
		feeds = nil
		feedErr = nil
	}
	if s.Proxy && s.Config.Mode == "active" {
		cfg := s.Config
		cfg.Mode = "report"
		s.setConfig(cfg, now)
	}
	s.Feeds = []ProbeFeedStatus{}
	for _, f := range feeds {
		s.Feeds = append(s.Feeds, f.ProbeFeedStatus)
	}
	s.prune(now)
	cursor, readErr := readProbeLog(m.path(probeLog), s.Cursor, func(e probeEvent) { s.observe(e, now, feeds) })
	s.Cursor = cursor
	s.LastRun = &now
	var observationError string
	switch {
	case readErr != nil:
		observationError = "The probe access log could not be read."
	case feedErr != nil:
		observationError = "The reputation cache could not be loaded."
	}
	return errors.Join(readErr, feedErr, m.reconcileProbeMonitor(ctx, &s, observationError))
}
