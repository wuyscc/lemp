package hostsecurity

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"strings"
	"time"
)

type Probes struct {
	Mode              string   `json:"mode"`
	Trusted           []string `json:"trusted_proxies"`
	Extended          *bool    `json:"extended_signatures,omitempty"`
	ExtendedAvailable *bool    `json:"extended_available,omitempty"`
}

func (m Manager) Probes() (Probes, error) {
	body, err := m.owned(probeFile)
	extended := strings.Contains(body, extendedProbeMarker)
	_, statErr := os.Stat(m.path(ExtendedProbeFilter))
	avail := statErr == nil
	out := Probes{Mode: "direct", Trusted: []string{}, Extended: &extended, ExtendedAvailable: &avail}
	for line := range strings.SplitSeq(body, "\n") {
		if prefixes, ok := strings.CutPrefix(line, "# Trusted proxies: "); ok {
			out.Mode = "proxy"
			out.Trusted = strings.Fields(prefixes)
		}
	}
	return out, err
}

func (m Manager) SetProbes(ctx context.Context, cfg Probes) error {
	if len(cfg.Trusted) > 128 || (cfg.Mode != "direct" && cfg.Mode != "proxy") || (cfg.Mode == "direct" && len(cfg.Trusted) > 0) {
		return validationSentinelError("mode", ErrInvalidProbePolicy)
	}
	if cfg.Mode == "proxy" && len(cfg.Trusted) == 0 {
		return validationSentinelError("trusted_proxies", ErrTrustedProxiesRequired)
	}
	for i, value := range cfg.Trusted {
		if addr, err := netip.ParseAddr(value); err == nil && addr.Zone() == "" {
			cfg.Trusted[i] = addr.Unmap().String()
		} else if cidr, err := netip.ParsePrefix(value); err == nil && cidr.Bits() != 0 {
			cfg.Trusted[i] = cidr.Masked().String()
		} else {
			return validationSentinelError("trusted_proxies", ErrInvalidTrustedProxy)
		}
	}
	ctx, releaseProbe, err := m.probeLock(ctx)
	if err != nil {
		return err
	}
	defer releaseProbe()
	ctx, unlock, err := m.lock(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	before, err := m.owned(probeFile)
	if err != nil {
		return err
	}
	var previous probeMonitorState
	if cfg.Mode == "proxy" {
		previous, err = m.loadProbeMonitor()
		if err != nil {
			return err
		}
	}
	extended := strings.Contains(before, extendedProbeMarker)
	if cfg.Extended != nil {
		extended = *cfg.Extended
	}
	if extended && cfg.Mode == "direct" {
		if _, err := os.Stat(m.path(ExtendedProbeFilter)); errors.Is(err, os.ErrNotExist) {
			return validationSentinelError("extended_signatures", ErrExtendedProbeFilterMissing)
		} else if err != nil {
			return err
		}
	}
	if cfg.Mode == "direct" && !extended {
		err = m.remove(probeFile)
	} else {
		body := managed
		if extended {
			body += extendedProbeMarker
		}
		if cfg.Mode == "proxy" {
			trusted := strings.Join(cfg.Trusted, " ")
			body += "# Trusted proxies: " + trusted + "\n"
			for _, jail := range []string{"meow-nginx-probe", "meow-nginx-bad-request", "nginx-http-auth", "nginx-botsearch", ExtendedProbeJail} {
				body += fmt.Sprintf("[%s]\nenabled = false\nignoreip = %%(known/ignoreip)s %s\n", jail, trusted)
			}
		} else {
			body += "[" + ExtendedProbeJail + "]\nenabled = true\n"
		}
		err = m.write(probeFile, []byte(body), 0644)
	}
	if err != nil {
		return err
	}
	if err := m.reloadJails(ctx); err != nil {
		return errors.Join(err, m.restoreProbePolicy(context.WithoutCancel(ctx), before))
	}
	if cfg.Mode == "proxy" && previous.Config.Mode == "active" {
		next := previous
		next.Proxy = true
		cfg := previous.Config
		cfg.Mode = "report"
		next.setConfig(cfg, time.Now().UTC())
		if err := m.commitProbeMonitor(ctx, &previous, &next); err != nil {
			return errors.Join(err, m.restoreProbePolicy(context.WithoutCancel(ctx), before))
		}
	}
	return nil
}

func (m Manager) restoreProbePolicy(ctx context.Context, before string) error {
	if before == "" {
		return errors.Join(m.remove(probeFile), m.reloadJails(ctx))
	}
	return errors.Join(m.write(probeFile, []byte(before), 0644), m.reloadJails(ctx))
}
