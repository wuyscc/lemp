// Package sysinfo reads host metrics from /proc and statfs. Missing sources
// (non-Linux dev machines, restricted containers) yield nil fields, never errors.
package sysinfo

import (
	"bufio"
	"bytes"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

type Mem struct {
	Total     uint64 `json:"total"`
	Used      uint64 `json:"used"`
	Available uint64 `json:"available"`
}

type Swap struct {
	Total uint64 `json:"total"`
	Used  uint64 `json:"used"`
}

type Disk struct {
	Path  string `json:"path"`
	Total uint64 `json:"total"`
	Used  uint64 `json:"used"`
	Free  uint64 `json:"free"`
}

// Metrics: a nil field means the value could not be read on this host.
type Metrics struct {
	CPUPercent    *float64    `json:"cpu_percent"`
	Cores         int         `json:"cores"`
	Mem           *Mem        `json:"mem"`
	Swap          *Swap       `json:"swap"`
	Disk          *Disk       `json:"disk"`
	Load          *[3]float64 `json:"load"`
	UptimeSeconds *float64    `json:"uptime_seconds"`
}

type cpuSample struct{ idle, total uint64 }

// Collector computes Metrics. CPU percent is the busy share between two
// /proc/stat samples: the previous call's, or one taken Gap earlier on first use.
type Collector struct {
	Root     string        // /proc (tests point this at fixtures)
	DiskPath string        // filesystem to report (sites_root)
	Gap      time.Duration // first-call sampling gap
	Now      func() time.Time
	Sleep    func(time.Duration)
	Statfs   func(path string) (total, free uint64, err error)

	mu      sync.Mutex
	prev    *cpuSample
	prevAt  time.Time
	lastPct *float64
}

func New(diskPath string) *Collector {
	return &Collector{Root: "/proc", DiskPath: diskPath, Gap: 250 * time.Millisecond, Now: time.Now, Sleep: time.Sleep, Statfs: statfs}
}

func statfs(path string) (total, free uint64, err error) {
	var st syscall.Statfs_t
	if err = syscall.Statfs(path, &st); err != nil {
		return
	}
	bs := uint64(st.Bsize)
	return uint64(st.Blocks) * bs, uint64(st.Bavail) * bs, nil
}

func (c *Collector) read(name string) []byte {
	b, err := os.ReadFile(filepath.Join(c.Root, name))
	if err != nil {
		return nil
	}
	return b
}

func (c *Collector) Collect() Metrics {
	var m Metrics
	m.CPUPercent, m.Cores = c.cpu()
	m.Mem, m.Swap = c.memory()
	if c.Statfs != nil && c.DiskPath != "" {
		if total, free, err := c.Statfs(c.DiskPath); err == nil && total > 0 {
			m.Disk = &Disk{Path: c.DiskPath, Total: total, Free: free, Used: total - min(free, total)}
		}
	}
	if f := strings.Fields(string(c.read("loadavg"))); len(f) >= 3 {
		var l [3]float64
		ok := true
		for i := range l {
			var err error
			if l[i], err = strconv.ParseFloat(f[i], 64); err != nil {
				ok = false
			}
		}
		if ok {
			m.Load = &l
		}
	}
	if f := strings.Fields(string(c.read("uptime"))); len(f) >= 1 {
		if u, err := strconv.ParseFloat(f[0], 64); err == nil {
			m.UptimeSeconds = &u
		}
	}
	return m
}

func (c *Collector) sample() (s cpuSample, cores int, ok bool) {
	sc := bufio.NewScanner(bytes.NewReader(c.read("stat")))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) == 0 || !strings.HasPrefix(f[0], "cpu") {
			continue
		}
		if f[0] != "cpu" {
			cores++
			continue
		}
		var v []uint64
		for _, x := range f[1:] {
			n, err := strconv.ParseUint(x, 10, 64)
			if err != nil {
				return s, 0, false
			}
			v = append(v, n)
		}
		if len(v) < 4 {
			return s, 0, false
		}
		// user nice system idle iowait irq softirq steal; guest time is already in user.
		for i, n := range v {
			if i < 8 {
				s.total += n
			}
		}
		s.idle = v[3]
		if len(v) > 4 {
			s.idle += v[4]
		}
		ok = true
	}
	return
}

func (c *Collector) cpu() (*float64, int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	cur, cores, ok := c.sample()
	if !ok {
		return nil, 0
	}
	now := c.Now()
	// Calls closer than a second reuse the last value: tiny deltas are noise.
	if c.lastPct != nil && now.Sub(c.prevAt) < time.Second {
		return c.lastPct, cores
	}
	prev := c.prev
	if prev == nil {
		first := cur
		prev = &first
		c.Sleep(c.Gap)
		if cur, _, ok = c.sample(); !ok {
			return nil, cores
		}
		now = c.Now()
	}
	c.prev, c.prevAt = &cur, now
	dt := cur.total - prev.total
	if cur.total < prev.total || dt == 0 {
		return c.lastPct, cores
	}
	pct := float64(dt-min(cur.idle-min(cur.idle, prev.idle), dt)) * 100 / float64(dt)
	c.lastPct = &pct
	return &pct, cores
}

func (c *Collector) memory() (*Mem, *Swap) {
	kb := map[string]uint64{}
	for _, l := range strings.Split(string(c.read("meminfo")), "\n") {
		k, v, ok := strings.Cut(l, ":")
		if !ok {
			continue
		}
		if f := strings.Fields(v); len(f) > 0 {
			if n, err := strconv.ParseUint(f[0], 10, 64); err == nil {
				kb[k] = n * 1024
			}
		}
	}
	total, ok := kb["MemTotal"]
	if !ok {
		return nil, nil
	}
	avail, ok := kb["MemAvailable"]
	if !ok {
		avail = kb["MemFree"] + kb["Buffers"] + kb["Cached"]
	}
	avail = min(avail, total)
	mem := &Mem{Total: total, Available: avail, Used: total - avail}
	var swap *Swap
	if st, ok := kb["SwapTotal"]; ok {
		swap = &Swap{Total: st, Used: st - min(kb["SwapFree"], st)}
	}
	return mem, swap
}

// DiskUsage returns the total and available bytes of the filesystem holding path.
func DiskUsage(path string) (total, free uint64, err error) { return statfs(path) }
