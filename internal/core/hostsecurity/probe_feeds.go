package hostsecurity

import (
	"context"
	"encoding/json"
	"errors"
	"net/netip"
	"os"
	"slices"
	"strings"
	"time"
)

type ProbeFeedStatus struct {
	Name    string     `json:"name"`
	Checked time.Time  `json:"checked"`
	Updated *time.Time `json:"updated,omitempty"`
	Error   string     `json:"error,omitempty"`
}

type probeFeed struct {
	ProbeFeedStatus
	Prefixes    []netip.Prefix
	Attribution string
}

type probeFeedFormat int

const (
	probeDropIPv4 probeFeedFormat = iota
	probeDropIPv6
	probeDShield
	probeFireHOL
	probeAddressList
)

var probePublishers = []struct {
	name, url      string
	format         probeFeedFormat
	period, maxAge time.Duration
}{
	{"Spamhaus DROP IPv4", "https://www.spamhaus.org/drop/drop_v4.json", probeDropIPv4, 24 * time.Hour, 48 * time.Hour},
	{"Spamhaus DROP IPv6", "https://www.spamhaus.org/drop/drop_v6.json", probeDropIPv6, 24 * time.Hour, 48 * time.Hour},
	{"SANS Internet Storm Center / DShield", "https://feeds.dshield.org/feeds/top10.txt", probeDShield, time.Hour, 6 * time.Hour},
	{"FireHOL Level 1", "https://raw.githubusercontent.com/firehol/blocklist-ipsets/master/firehol_level1.netset", probeFireHOL, time.Hour, 48 * time.Hour},
	{"blocklist.de", "https://lists.blocklist.de/lists/all.txt", probeAddressList, 30 * time.Minute, 6 * time.Hour},
}

const probeFeedsPath = "/var/lib/lemp/probe-monitor/feeds.json"

func (p probeManager) refreshProbeFeeds(ctx context.Context, now time.Time) ([]probeFeed, error) {
	feeds := make([]probeFeed, len(probePublishers))
	if data, err := os.ReadFile(p.path(probeFeedsPath)); err == nil {
		if err := restoreProbeFeedCache(data, feeds); err != nil {
			return nil, errors.New("invalid reputation cache")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	changed := false
	for i, publisher := range probePublishers {
		f := &feeds[i]
		f.Name = publisher.name
		if now.Sub(f.Checked) < publisher.period {
			continue
		}
		changed = true
		f.Checked = now
		download, cancel := context.WithTimeout(ctx, 5*time.Second)
		data, _, err := fetchClamFeed(download, publisher.url, 2<<20)
		cancel()
		if err != nil {
			f.Error = "Publisher download failed"
			continue
		}
		prefixes, updated, err := parseProbeFeed(string(data), publisher.format, now)
		if err != nil {
			f.Error = "Publisher returned invalid data"
			continue
		}
		f.Error = ""
		f.Prefixes = prefixes
		f.Updated = &updated
		f.Attribution = publisher.name
		if publisher.format == probeDropIPv4 || publisher.format == probeDropIPv6 {
			_, metadata, _ := strings.Cut(strings.TrimSpace(string(data)), "\n")
			if idx := strings.LastIndexByte(metadata, '\n'); idx >= 0 {
				metadata = metadata[idx+1:]
			}
			var row struct{ Copyright string }
			if json.Unmarshal([]byte(metadata), &row) == nil && row.Copyright != "" {
				f.Attribution = row.Copyright
			}
		}
	}
	if changed {
		data, err := json.Marshal(feeds)
		if err != nil {
			return nil, err
		}
		if err := p.write(probeFeedsPath, data, 0600); err != nil {
			return nil, err
		}
	}
	return feeds, nil
}

func restoreProbeFeedCache(data []byte, feeds []probeFeed) error {
	var cached []probeFeed
	if err := json.Unmarshal(data, &cached); err != nil {
		return err
	}
	for i, publisher := range probePublishers {
		if at := slices.IndexFunc(cached, func(f probeFeed) bool { return f.Name == publisher.name }); at >= 0 {
			feeds[i] = cached[at]
		}
	}
	return nil
}

func parseProbeFeed(data string, format probeFeedFormat, now time.Time) ([]netip.Prefix, time.Time, error) {
	updated := now
	var prefixes []netip.Prefix
	drop := format == probeDropIPv4 || format == probeDropIPv6
	var metadata bool
	invalid := errors.New("invalid reputation feed")
	for line := range strings.SplitSeq(strings.TrimSpace(data), "\n") {
		line = strings.TrimSpace(line)
		if format == probeFireHOL {
			if _, stamp, ok := strings.Cut(line, ":"); ok && strings.HasPrefix(line, "# This File Date") {
				var err error
				updated, err = time.Parse(time.UnixDate, strings.TrimSpace(stamp))
				if err != nil {
					return nil, time.Time{}, invalid
				}
				metadata = true
				continue
			}
		}
		if line == "" || (!drop && (strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";"))) {
			continue
		}
		var p netip.Prefix
		switch {
		case drop:
			var row struct {
				CIDR      string
				Type      string
				Timestamp int64
				Copyright string
			}
			if json.Unmarshal([]byte(line), &row) != nil {
				return nil, time.Time{}, invalid
			}
			if row.Type != "" && row.Timestamp > 0 && row.Copyright != "" {
				metadata = true
				updated = time.Unix(row.Timestamp, 0).UTC()
				continue
			}
			parsed, err := netip.ParsePrefix(row.CIDR)
			if err != nil || parsed.Addr().Is4() != (format == probeDropIPv4) {
				return nil, time.Time{}, invalid
			}
			p = parsed.Masked()
		case format == probeFireHOL:
			ipv4, err := netip.ParsePrefix(line)
			if err != nil {
				ipv4, err = probeAddressPrefix(line)
			}
			if err != nil || !ipv4.Addr().Is4() || ipv4.Bits() == 0 {
				return nil, time.Time{}, invalid
			}
			p = ipv4.Masked()
			if !p.Addr().IsGlobalUnicast() || p.Addr().IsPrivate() {
				continue
			}
		default:
			address := line
			if format == probeDShield {
				address = strings.Fields(line)[0]
			}
			var err error
			p, err = probeAddressPrefix(address)
			if err != nil {
				return nil, time.Time{}, invalid
			}
		}
		if !p.IsValid() || p.Bits() == 0 || !p.Addr().IsGlobalUnicast() || len(prefixes) >= 50000 {
			return nil, time.Time{}, invalid
		}
		prefixes = append(prefixes, p)
	}
	if len(prefixes) == 0 || (drop || format == probeFireHOL) && !metadata || updated.After(now.Add(5*time.Minute)) {
		return nil, time.Time{}, invalid
	}
	if format == probeAddressList {
		slices.SortFunc(prefixes, compareProbeAddress)
		prefixes = slices.Compact(prefixes)
	}
	return prefixes, updated, nil
}

func probeAddressPrefix(address string) (netip.Prefix, error) {
	ip, err := netip.ParseAddr(address)
	if err != nil {
		return netip.Prefix{}, err
	}
	if ip.Zone() != "" {
		return netip.Prefix{}, errors.New("unexpected address zone")
	}
	ip = ip.Unmap()
	return netip.PrefixFrom(ip, ip.BitLen()), nil
}

func compareProbeAddress(a, b netip.Prefix) int { return a.Addr().Compare(b.Addr()) }

func probeSources(ip netip.Addr, feeds []probeFeed, now time.Time) []string {
	var out []string
	for i, f := range feeds {
		if i >= len(probePublishers) || f.Updated == nil || now.Sub(*f.Updated) >= probePublishers[i].maxAge {
			continue
		}
		var match bool
		if probePublishers[i].format == probeAddressList {
			_, match = slices.BinarySearchFunc(f.Prefixes, netip.PrefixFrom(ip, ip.BitLen()), compareProbeAddress)
		} else {
			match = slices.ContainsFunc(f.Prefixes, func(p netip.Prefix) bool { return p.Contains(ip) })
		}
		if match {
			out = append(out, f.Name)
		}
	}
	return out
}
