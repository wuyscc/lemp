// Package tune holds the pure sizing maths for MariaDB/MySQL, PHP-FPM and nginx
// (a port of init/lib/tune.sh). All arithmetic is integer, in the order the
// bash wrote it.
package tune

import (
	"bytes"
	"fmt"
	"io"
	"strconv"
)

// Inputs are the knobs for Calc.
type Inputs struct {
	RAMMB, CPUs int
	Role        string // web|shared|db; anything else (or "") is shared
	AvgMB       int    // RAM per PHP request; <=0 means 64
	HavePHP     bool   // every PHP worker may hold a DB connection
	HaveDB      bool
	Engine      string // DB engine name; non-empty adds the DB line to Report
	PM          string // explicit PHP-FPM process manager; "" = PMDefault
}

// Plan is the computed sizing.
type Plan struct {
	DBPool, DBLog, DBConn, DBTmp, DBTables, DBThreadCache int
	FPMMax, FPMStart, FPMMinSP, FPMMaxSP, OPC, NgxConn    int
	PMDefault                                             string
}

// clamp copies the bash helper: the lower bound is applied first, then the
// upper bound, so hi wins when lo > hi.
func clamp(v, lo, hi int) int {
	if v < lo {
		v = lo
	}
	if v > hi {
		v = hi
	}
	return v
}

func avgOf(in Inputs) int {
	if in.AvgMB <= 0 {
		return 64
	}
	return in.AvgMB
}

func roleOf(in Inputs) string {
	if in.Role == "" {
		return "shared"
	}
	return in.Role
}

// Calc ports tune_calc.
func Calc(in Inputs) Plan {
	ram, cpus, avg := in.RAMMB, in.CPUs, avgOf(in)
	var dbpct, phppct int
	switch in.Role {
	case "web":
		dbpct, phppct = 20, 60
	case "db":
		dbpct, phppct = 60, 15
	default:
		dbpct, phppct = 35, 40
	}
	var p Plan
	p.DBPool = clamp(ram*dbpct/100/64*64, 64, ram*70/100)
	p.DBLog = clamp(p.DBPool/4/16*16, 64, 2048)
	switch {
	case ram < 1024:
		p.DBConn, p.DBTmp, p.DBTables = 40, 16, 1000
	case ram < 2048:
		p.DBConn, p.DBTmp, p.DBTables = 60, 32, 1000
	case ram < 4096:
		p.DBConn, p.DBTmp, p.DBTables = 100, 64, 2000
	case ram < 8192:
		p.DBConn, p.DBTmp, p.DBTables = 150, 64, 2000
	case ram < 16384:
		p.DBConn, p.DBTmp, p.DBTables = 250, 128, 4000
	default:
		p.DBConn, p.DBTmp, p.DBTables = 400, 128, 4000
	}
	p.DBThreadCache = clamp(cpus*4, 8, 64)

	p.FPMMax = clamp(ram*phppct/100/avg, 4, 400)
	p.FPMStart = clamp(cpus*4, 2, p.FPMMax)
	p.FPMMinSP = clamp(cpus*2, 1, p.FPMStart)
	p.FPMMaxSP = clamp(cpus*6, p.FPMStart, p.FPMMax)
	switch {
	case ram < 2048:
		p.OPC = 128
	case ram < 8192:
		p.OPC = 192
	default:
		p.OPC = 256
	}
	if ram < 2048 {
		p.PMDefault = "ondemand"
	} else {
		p.PMDefault = "dynamic"
	}
	if in.HavePHP && p.DBConn < p.FPMMax+30 {
		p.DBConn = p.FPMMax + 30
	}
	switch {
	case ram < 2048:
		p.NgxConn = 1024
	case ram < 8192:
		p.NgxConn = 2048
	default:
		p.NgxConn = 4096
	}
	return p
}

// Detect ports tune_detect: RAM from /proc/meminfo MemTotal (kB, truncated to
// MB), 1024 MB if missing/unparseable/<=0; CPUs from cpus(), 1 if <=0 or cpus is nil.
// Positive overrides win.
func Detect(readFile func(string) ([]byte, error), cpus func() int, ramOverrideMB, cpuOverride int) (ramMB, cpu int) {
	ramMB = ramOverrideMB
	if ramMB <= 0 {
		ramMB = 0
		if b, err := readFile("/proc/meminfo"); err == nil {
			ramMB = memTotalMB(b)
		}
	}
	if ramMB <= 0 {
		ramMB = 1024
	}
	cpu = cpuOverride
	if cpu <= 0 && cpus != nil {
		cpu = cpus()
	}
	if cpu <= 0 {
		cpu = 1
	}
	return ramMB, cpu
}

func memTotalMB(b []byte) int {
	for _, line := range bytes.Split(b, []byte("\n")) {
		f := bytes.Fields(line)
		if len(f) >= 2 && string(f[0]) == "MemTotal:" {
			kb, err := strconv.Atoi(string(f[1]))
			if err != nil || kb < 0 {
				return 0
			}
			return kb / 1024
		}
	}
	return 0
}

// Report ports tune_report as plain text (no colours; the bash printed with
// printf only). Task 11 callers may pass a writer that indents or styles.
func (p Plan) Report(in Inputs, w io.Writer) {
	fmt.Fprintf(w, "  %-24s %d MB RAM, %d CPU, role %s, %d MB per PHP request\n", "Server", in.RAMMB, in.CPUs, roleOf(in), avgOf(in))
	if in.Engine != "" {
		fmt.Fprintf(w, "  %-24s buffer pool %d MB, redo log %d MB, max_connections %d, tmp tables %d MB\n",
			in.Engine, p.DBPool, p.DBLog, p.DBConn, p.DBTmp)
	}
	pm := in.PM
	if pm == "" {
		pm = p.PMDefault
	}
	fmt.Fprintf(w, "  %-24s %s, max_children %d (start %d, spare %d-%d), OPcache %d MB\n",
		"PHP-FPM", pm, p.FPMMax, p.FPMStart, p.FPMMinSP, p.FPMMaxSP, p.OPC)
	fmt.Fprintf(w, "  %-24s worker_connections %d\n", "nginx", p.NgxConn)
}
