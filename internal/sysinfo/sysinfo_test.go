package sysinfo

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func fixture(t *testing.T, files map[string]string) string {
	t.Helper()
	d := t.TempDir()
	for n, c := range files {
		if err := os.WriteFile(filepath.Join(d, n), []byte(c), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return d
}

func TestCollect(t *testing.T) {
	root := fixture(t, map[string]string{
		"stat":    "cpu  100 0 100 800 0 0 0 0 0 0\ncpu0 50 0 50 400 0 0 0 0 0 0\ncpu1 50 0 50 400 0 0 0 0 0 0\nintr 1\n",
		"meminfo": "MemTotal: 1000 kB\nMemFree: 100 kB\nMemAvailable: 400 kB\nSwapTotal: 200 kB\nSwapFree: 150 kB\n",
		"loadavg": "0.50 1.25 2.00 1/100 999\n",
		"uptime":  "12345.67 999.00\n",
	})
	c := New("/srv")
	c.Root = root
	c.Sleep = func(time.Duration) {
		// Second sample: +100 total, +50 idle -> 50% busy.
		os.WriteFile(filepath.Join(root, "stat"), []byte("cpu  125 0 125 850 0 0 0 0 0 0\ncpu0 1 0 0 0\ncpu1 1 0 0 0\n"), 0o644)
	}
	c.Statfs = func(string) (uint64, uint64, error) { return 1000, 250, nil }
	m := c.Collect()
	if m.CPUPercent == nil || *m.CPUPercent != 50 || m.Cores != 2 {
		t.Fatalf("cpu %v cores %d", m.CPUPercent, m.Cores)
	}
	if *m.Mem != (Mem{Total: 1024000, Available: 409600, Used: 614400}) || *m.Swap != (Swap{Total: 204800, Used: 51200}) {
		t.Fatalf("mem %+v swap %+v", m.Mem, m.Swap)
	}
	if *m.Disk != (Disk{Path: "/srv", Total: 1000, Free: 250, Used: 750}) {
		t.Fatalf("disk %+v", m.Disk)
	}
	if *m.Load != [3]float64{0.5, 1.25, 2} || *m.UptimeSeconds != 12345.67 {
		t.Fatalf("load %v up %v", m.Load, m.UptimeSeconds)
	}
}

func TestCPUDeltaBetweenCalls(t *testing.T) {
	root := fixture(t, map[string]string{"stat": "cpu  0 0 0 100 0 0 0 0\n"})
	now := time.Unix(1000, 0)
	c := New("")
	c.Root, c.Now, c.Sleep = root, func() time.Time { return now }, func(time.Duration) {}
	c.Collect() // primes (delta 0 -> nil)
	write := func(s string) { os.WriteFile(filepath.Join(root, "stat"), []byte(s), 0o644) }
	now = now.Add(5 * time.Second)
	write("cpu  75 0 0 125 0 0 0 0\n") // +100 total, 75 busy
	if p := c.Collect().CPUPercent; p == nil || *p != 75 {
		t.Fatalf("got %v", p)
	}
	now = now.Add(100 * time.Millisecond)
	write("cpu  75 0 0 1125 0 0 0 0\n")
	if p := c.Collect().CPUPercent; p == nil || *p != 75 {
		t.Fatalf("rapid call should reuse cache, got %v", p)
	}
}

func TestMissingSources(t *testing.T) {
	c := New("/nope")
	c.Root = filepath.Join(t.TempDir(), "absent")
	c.Statfs = func(string) (uint64, uint64, error) { return 0, 0, errors.New("x") }
	m := c.Collect()
	if m.CPUPercent != nil || m.Mem != nil || m.Swap != nil || m.Disk != nil || m.Load != nil || m.UptimeSeconds != nil || m.Cores != 0 {
		t.Fatalf("%+v", m)
	}
}

func TestRealStatfs(t *testing.T) {
	total, free, err := statfs(t.TempDir())
	if err != nil || total == 0 || free > total {
		t.Fatal(total, free, err)
	}
}
