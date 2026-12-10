package fail2ban

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/netip"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"meow/internal/core/sys"
)

const (
	MaxJails     = 50
	MaxBannedIPs = 100
)

type Jail struct {
	Name            string   `json:"name"`
	CurrentlyFailed int      `json:"currently_failed"`
	TotalFailed     int      `json:"total_failed"`
	CurrentlyBanned int      `json:"currently_banned"`
	TotalBanned     int      `json:"total_banned"`
	BannedIPs       []string `json:"banned_ips"`
	IPsTruncated    bool     `json:"ips_truncated"` // BannedIPs holds only the first MaxBannedIPs
}

// Status: Installed false = no fail2ban-client; Running false = installed
// but the server did not answer.
type Status struct {
	Installed bool   `json:"installed"`
	Running   bool   `json:"running"`
	Jails     []Jail `json:"jails"`
	Truncated bool   `json:"truncated"` // more than MaxJails jails exist
}

type Client struct {
	Runner sys.Runner
	Env    []string
}

func (c Client) run(ctx context.Context, args ...string) (sys.Result, error) {
	return c.Runner.Run(ctx, sys.Cmd{Name: "fail2ban-client", Args: args, Env: c.Env})
}

var ErrInvalid = errors.New("invalid Fail2ban input")

func Validate(jail, ip string) (netip.Addr, error) {
	if !JailRe.MatchString(jail) {
		return netip.Addr{}, fmt.Errorf("%w: invalid jail name", ErrInvalid)
	}
	addr, err := netip.ParseAddr(ip)
	if err != nil || addr.Zone() != "" {
		return netip.Addr{}, fmt.Errorf("%w: enter a single IPv4 or IPv6 address", ErrInvalid)
	}
	return addr.Unmap(), nil
}

func (c Client) Change(ctx context.Context, jail, ip string, ban bool) error {
	addr, err := Validate(jail, ip)
	if err != nil {
		return err
	}
	status, err := c.run(ctx, "status")
	if err != nil {
		return fmt.Errorf("could not contact Fail2ban: %w", err)
	}
	if !slices.Contains(parseJailList(string(status.Stdout)), jail) {
		return fmt.Errorf("%w: jail is not running", ErrInvalid)
	}
	action := "unbanip"
	if ban {
		action = "banip"
	}
	if _, err := c.run(ctx, "set", jail, action, addr.String()); err != nil {
		return fmt.Errorf("Fail2ban %s failed: %w", action, err)
	}
	return nil
}

// JailRe is the shape of a fail2ban jail name (checked before it reaches argv).
var JailRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$`)

func (c Client) Status(ctx context.Context) (Status, error) {
	res := Status{Jails: []Jail{}}
	r, err := c.run(ctx, "status")
	if err != nil {
		if ctx.Err() != nil {
			return res, ctx.Err()
		}
		res.Installed = !errors.Is(err, exec.ErrNotFound) && !errors.Is(err, fs.ErrNotExist)
		return res, nil
	}
	res.Installed, res.Running = true, true
	names := parseJailList(string(r.Stdout))
	if len(names) > MaxJails {
		names, res.Truncated = names[:MaxJails], true
	}
	for _, n := range names {
		jres, err := c.run(ctx, "status", n)
		if err != nil {
			if ctx.Err() != nil {
				return res, ctx.Err()
			}
			res.Jails = append(res.Jails, Jail{Name: n, BannedIPs: []string{}})
			continue
		}
		res.Jails = append(res.Jails, parseJail(n, string(jres.Stdout)))
	}
	return res, nil
}

// parseJailList reads the "Jail list:" line of `fail2ban-client status`, keeping only valid names.
func parseJailList(out string) []string {
	names := []string{}
	for _, l := range strings.Split(out, "\n") {
		if _, v, ok := strings.Cut(l, "Jail list:"); ok {
			for _, n := range strings.FieldsFunc(v, func(r rune) bool { return r == ',' || r == ' ' || r == '\t' }) {
				if JailRe.MatchString(n) {
					names = append(names, n)
				}
			}
		}
	}
	return names
}

func parseJail(name, out string) Jail {
	j := Jail{Name: name, BannedIPs: []string{}}
	for _, l := range strings.Split(out, "\n") {
		k, v, ok := strings.Cut(l, ":")
		if !ok {
			continue
		}
		k, v = strings.TrimLeft(k, "|`- \t"), strings.TrimSpace(v)
		switch k {
		case "Currently failed":
			j.CurrentlyFailed, _ = strconv.Atoi(v)
		case "Total failed":
			j.TotalFailed, _ = strconv.Atoi(v)
		case "Currently banned":
			j.CurrentlyBanned, _ = strconv.Atoi(v)
		case "Total banned":
			j.TotalBanned, _ = strconv.Atoi(v)
		case "Banned IP list":
			for _, f := range strings.Fields(v) {
				if _, err := netip.ParseAddr(f); err != nil {
					continue
				}
				if len(j.BannedIPs) == MaxBannedIPs {
					j.IPsTruncated = true
					break
				}
				j.BannedIPs = append(j.BannedIPs, f)
			}
		}
	}
	return j
}
