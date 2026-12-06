package tune

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"testing"
)

func calc(ram, cpu int, role string, avg int, php bool) Plan {
	return Calc(Inputs{RAMMB: ram, CPUs: cpu, Role: role, AvgMB: avg, HavePHP: php})
}

func TestGoldenFromOracle(t *testing.T) {
	// 1G/2c shared (tune_test.sh)
	p := calc(1024, 2, "shared", 64, true)
	want := Plan{DBPool: 320, DBLog: 80, DBConn: 60, DBTmp: 32, DBTables: 1000, DBThreadCache: 8,
		FPMMax: 6, FPMStart: 6, FPMMinSP: 4, FPMMaxSP: 6, OPC: 128, NgxConn: 1024, PMDefault: "ondemand"}
	if p != want {
		t.Fatalf("got %+v want %+v", p, want)
	}
	p = calc(16384, 8, "shared", 64, true)
	if p.DBPool != 5696 || p.DBLog != 1424 || p.FPMMax != 102 || p.FPMStart != 32 || p.FPMMinSP != 16 || p.FPMMaxSP != 48 ||
		p.DBConn != 400 || p.PMDefault != "dynamic" || p.OPC != 256 || p.NgxConn != 4096 {
		t.Fatalf("16G/8c shared: %+v", p)
	}
	if p := calc(1024, 2, "shared", 128, true); p.FPMMax != 4 {
		t.Fatalf("heavier requests: %d", p.FPMMax)
	}
	p = calc(8192, 4, "web", 40, true)
	if p.DBConn < p.FPMMax+30 {
		t.Fatalf("conns %d max %d", p.DBConn, p.FPMMax)
	}
	if p := calc(8192, 4, "db", 64, false); p.DBConn != 250 {
		t.Fatalf("no PHP conns: %d", p.DBConn)
	}
}

func TestHandComputedRows(t *testing.T) {
	// values from running bash tune_calc on init/lib/tune.sh
	cases := []struct {
		ram, cpu int
		role     string
		want     Plan
	}{
		{1024, 1, "shared", Plan{320, 80, 60, 32, 1000, 8, 6, 4, 2, 6, 128, 1024, "ondemand"}},
		{4096, 4, "web", Plan{768, 192, 150, 64, 2000, 16, 38, 16, 8, 24, 192, 2048, "dynamic"}},
		{16384, 8, "db", Plan{9792, 2048, 400, 128, 4000, 32, 38, 32, 16, 38, 256, 4096, "dynamic"}},
	}
	for _, c := range cases {
		if got := calc(c.ram, c.cpu, c.role, 0, true); got != c.want {
			t.Errorf("%d/%d/%s: got %+v want %+v", c.ram, c.cpu, c.role, got, c.want)
		}
	}
}

func TestDefaultRoleIsShared(t *testing.T) {
	if calc(2048, 2, "", 64, true) != calc(2048, 2, "shared", 64, true) || calc(2048, 2, "bogus", 64, true) != calc(2048, 2, "shared", 64, true) {
		t.Fatal("default role should be shared")
	}
}

func TestInvariants(t *testing.T) {
	for _, ram := range []int{256, 512, 1024, 2048, 4096, 8192, 16384, 512 * 1024} {
		for _, cpu := range []int{1, 2, 4, 256} {
			for _, role := range []string{"web", "shared", "db"} {
				p := calc(ram, cpu, role, 64, true)
				id := fmt.Sprintf("%d/%d/%s %+v", ram, cpu, role, p)
				for _, v := range []int{p.DBPool, p.DBLog, p.DBConn, p.DBTmp, p.DBTables, p.DBThreadCache, p.FPMMax, p.FPMStart, p.FPMMinSP, p.FPMMaxSP, p.OPC, p.NgxConn} {
					if v <= 0 {
						t.Errorf("non-positive: %s", id)
					}
				}
				// the bash clamp lets the upper bound win, so tiny RAM can have pool == 64 > 70%
				if p.DBPool > ram*70/100 && p.DBPool != 64 {
					t.Errorf("pool: %s", id)
				}
				if p.FPMStart > p.FPMMax || p.FPMMinSP > p.FPMStart || p.FPMMaxSP < p.FPMStart || p.FPMMaxSP > p.FPMMax {
					t.Errorf("fpm order: %s", id)
				}
				if p.DBConn < p.FPMMax+30 {
					t.Errorf("conn: %s", id)
				}
			}
		}
	}
}

func TestGridMatchesBash(t *testing.T) {
	for _, line := range strings.Split(strings.TrimSpace(oracleGrid), "\n") {
		var ram, cpu int
		var role, pm string
		var w Plan
		n, err := fmt.Sscan(line, &ram, &cpu, &role, &w.DBPool, &w.DBLog, &w.DBConn, &w.DBTmp, &w.DBTables, &w.DBThreadCache,
			&w.FPMMax, &w.FPMStart, &w.FPMMinSP, &w.FPMMaxSP, &w.OPC, &w.NgxConn, &pm)
		if err != nil || n != 16 {
			t.Fatalf("bad golden line %q: %v", line, err)
		}
		w.PMDefault = pm
		if got := calc(ram, cpu, role, 64, true); got != w {
			t.Errorf("%d/%d/%s: got %+v want %+v", ram, cpu, role, got, w)
		}
	}
}

func TestDetect(t *testing.T) {
	mem := func(s string) func(string) ([]byte, error) {
		return func(p string) ([]byte, error) {
			if p != "/proc/meminfo" {
				t.Errorf("path %q", p)
			}
			return []byte(s), nil
		}
	}
	cpus := func(n int) func() int { return func() int { return n } }
	ok := "MemTotal:        8167848 kB\nMemFree: 1 kB\n"
	if r, c := Detect(mem(ok), cpus(4), 0, 0); r != 7976 || c != 4 { // 8167848/1024 truncated
		t.Errorf("got %d/%d", r, c)
	}
	for _, s := range []string{"", "MemTotal: junk kB\n", "MemTotal: 0 kB\n", "Other: 5 kB\n", "MemTotal: 500 kB\n"} {
		if r, c := Detect(mem(s), cpus(0), 0, 0); r != 1024 || c != 1 {
			t.Errorf("%q: got %d/%d", s, r, c)
		}
	}
	bad := func(string) ([]byte, error) { return nil, errors.New("nope") }
	if r, c := Detect(bad, cpus(-3), 0, 0); r != 1024 || c != 1 {
		t.Errorf("err: %d/%d", r, c)
	}
	if r, c := Detect(mem(ok), cpus(4), 2048, 3); r != 2048 || c != 3 {
		t.Errorf("override: %d/%d", r, c)
	}
	if r, c := Detect(bad, cpus(4), -1, -1); r != 1024 || c != 4 {
		t.Errorf("neg override: %d/%d", r, c)
	}
}

func TestReport(t *testing.T) {
	in := Inputs{RAMMB: 4096, CPUs: 4, Role: "web", AvgMB: 64, HavePHP: true, HaveDB: true, Engine: "mariadb"}
	var b bytes.Buffer
	Calc(in).Report(in, &b)
	want := "  Server                   4096 MB RAM, 4 CPU, role web, 64 MB per PHP request\n" +
		"  mariadb                  buffer pool 768 MB, redo log 192 MB, max_connections 150, tmp tables 64 MB\n" +
		"  PHP-FPM                  dynamic, max_children 38 (start 16, spare 8-24), OPcache 192 MB\n" +
		"  nginx                    worker_connections 2048\n"
	if b.String() != want {
		t.Fatalf("got\n%q\nwant\n%q", b.String(), want)
	}
	// no engine: DB line omitted; explicit PM wins; empty role/avg print defaults
	in = Inputs{RAMMB: 4096, CPUs: 4, PM: "ondemand"}
	b.Reset()
	Calc(in).Report(in, &b)
	want = "  Server                   4096 MB RAM, 4 CPU, role shared, 64 MB per PHP request\n" +
		"  PHP-FPM                  ondemand, max_children 25 (start 16, spare 8-24), OPcache 192 MB\n" +
		"  nginx                    worker_connections 2048\n"
	if b.String() != want {
		t.Fatalf("got\n%q\nwant\n%q", b.String(), want)
	}
}

const oracleGrid = `
256 1 web 64 64 40 16 1000 8 4 4 2 4 128 1024 ondemand
256 1 shared 64 64 40 16 1000 8 4 4 2 4 128 1024 ondemand
256 1 db 128 64 40 16 1000 8 4 4 2 4 128 1024 ondemand
256 2 web 64 64 40 16 1000 8 4 4 4 4 128 1024 ondemand
256 2 shared 64 64 40 16 1000 8 4 4 4 4 128 1024 ondemand
256 2 db 128 64 40 16 1000 8 4 4 4 4 128 1024 ondemand
256 4 web 64 64 40 16 1000 16 4 4 4 4 128 1024 ondemand
256 4 shared 64 64 40 16 1000 16 4 4 4 4 128 1024 ondemand
256 4 db 128 64 40 16 1000 16 4 4 4 4 128 1024 ondemand
256 256 web 64 64 40 16 1000 64 4 4 4 4 128 1024 ondemand
256 256 shared 64 64 40 16 1000 64 4 4 4 4 128 1024 ondemand
256 256 db 128 64 40 16 1000 64 4 4 4 4 128 1024 ondemand
512 1 web 64 64 40 16 1000 8 4 4 2 4 128 1024 ondemand
512 1 shared 128 64 40 16 1000 8 4 4 2 4 128 1024 ondemand
512 1 db 256 64 40 16 1000 8 4 4 2 4 128 1024 ondemand
512 2 web 64 64 40 16 1000 8 4 4 4 4 128 1024 ondemand
512 2 shared 128 64 40 16 1000 8 4 4 4 4 128 1024 ondemand
512 2 db 256 64 40 16 1000 8 4 4 4 4 128 1024 ondemand
512 4 web 64 64 40 16 1000 16 4 4 4 4 128 1024 ondemand
512 4 shared 128 64 40 16 1000 16 4 4 4 4 128 1024 ondemand
512 4 db 256 64 40 16 1000 16 4 4 4 4 128 1024 ondemand
512 256 web 64 64 40 16 1000 64 4 4 4 4 128 1024 ondemand
512 256 shared 128 64 40 16 1000 64 4 4 4 4 128 1024 ondemand
512 256 db 256 64 40 16 1000 64 4 4 4 4 128 1024 ondemand
1024 1 web 192 64 60 32 1000 8 9 4 2 6 128 1024 ondemand
1024 1 shared 320 80 60 32 1000 8 6 4 2 6 128 1024 ondemand
1024 1 db 576 144 60 32 1000 8 4 4 2 4 128 1024 ondemand
1024 2 web 192 64 60 32 1000 8 9 8 4 9 128 1024 ondemand
1024 2 shared 320 80 60 32 1000 8 6 6 4 6 128 1024 ondemand
1024 2 db 576 144 60 32 1000 8 4 4 4 4 128 1024 ondemand
1024 4 web 192 64 60 32 1000 16 9 9 8 9 128 1024 ondemand
1024 4 shared 320 80 60 32 1000 16 6 6 6 6 128 1024 ondemand
1024 4 db 576 144 60 32 1000 16 4 4 4 4 128 1024 ondemand
1024 256 web 192 64 60 32 1000 64 9 9 9 9 128 1024 ondemand
1024 256 shared 320 80 60 32 1000 64 6 6 6 6 128 1024 ondemand
1024 256 db 576 144 60 32 1000 64 4 4 4 4 128 1024 ondemand
2048 1 web 384 96 100 64 2000 8 19 4 2 6 192 2048 dynamic
2048 1 shared 704 176 100 64 2000 8 12 4 2 6 192 2048 dynamic
2048 1 db 1216 304 100 64 2000 8 4 4 2 4 192 2048 dynamic
2048 2 web 384 96 100 64 2000 8 19 8 4 12 192 2048 dynamic
2048 2 shared 704 176 100 64 2000 8 12 8 4 12 192 2048 dynamic
2048 2 db 1216 304 100 64 2000 8 4 4 4 4 192 2048 dynamic
2048 4 web 384 96 100 64 2000 16 19 16 8 19 192 2048 dynamic
2048 4 shared 704 176 100 64 2000 16 12 12 8 12 192 2048 dynamic
2048 4 db 1216 304 100 64 2000 16 4 4 4 4 192 2048 dynamic
2048 256 web 384 96 100 64 2000 64 19 19 19 19 192 2048 dynamic
2048 256 shared 704 176 100 64 2000 64 12 12 12 12 192 2048 dynamic
2048 256 db 1216 304 100 64 2000 64 4 4 4 4 192 2048 dynamic
4096 1 web 768 192 150 64 2000 8 38 4 2 6 192 2048 dynamic
4096 1 shared 1408 352 150 64 2000 8 25 4 2 6 192 2048 dynamic
4096 1 db 2432 608 150 64 2000 8 9 4 2 6 192 2048 dynamic
4096 2 web 768 192 150 64 2000 8 38 8 4 12 192 2048 dynamic
4096 2 shared 1408 352 150 64 2000 8 25 8 4 12 192 2048 dynamic
4096 2 db 2432 608 150 64 2000 8 9 8 4 9 192 2048 dynamic
4096 4 web 768 192 150 64 2000 16 38 16 8 24 192 2048 dynamic
4096 4 shared 1408 352 150 64 2000 16 25 16 8 24 192 2048 dynamic
4096 4 db 2432 608 150 64 2000 16 9 9 8 9 192 2048 dynamic
4096 256 web 768 192 150 64 2000 64 38 38 38 38 192 2048 dynamic
4096 256 shared 1408 352 150 64 2000 64 25 25 25 25 192 2048 dynamic
4096 256 db 2432 608 150 64 2000 64 9 9 9 9 192 2048 dynamic
8192 1 web 1600 400 250 128 4000 8 76 4 2 6 256 4096 dynamic
8192 1 shared 2816 704 250 128 4000 8 51 4 2 6 256 4096 dynamic
8192 1 db 4864 1216 250 128 4000 8 19 4 2 6 256 4096 dynamic
8192 2 web 1600 400 250 128 4000 8 76 8 4 12 256 4096 dynamic
8192 2 shared 2816 704 250 128 4000 8 51 8 4 12 256 4096 dynamic
8192 2 db 4864 1216 250 128 4000 8 19 8 4 12 256 4096 dynamic
8192 4 web 1600 400 250 128 4000 16 76 16 8 24 256 4096 dynamic
8192 4 shared 2816 704 250 128 4000 16 51 16 8 24 256 4096 dynamic
8192 4 db 4864 1216 250 128 4000 16 19 16 8 19 256 4096 dynamic
8192 256 web 1600 400 250 128 4000 64 76 76 76 76 256 4096 dynamic
8192 256 shared 2816 704 250 128 4000 64 51 51 51 51 256 4096 dynamic
8192 256 db 4864 1216 250 128 4000 64 19 19 19 19 256 4096 dynamic
16384 1 web 3264 816 400 128 4000 8 153 4 2 6 256 4096 dynamic
16384 1 shared 5696 1424 400 128 4000 8 102 4 2 6 256 4096 dynamic
16384 1 db 9792 2048 400 128 4000 8 38 4 2 6 256 4096 dynamic
16384 2 web 3264 816 400 128 4000 8 153 8 4 12 256 4096 dynamic
16384 2 shared 5696 1424 400 128 4000 8 102 8 4 12 256 4096 dynamic
16384 2 db 9792 2048 400 128 4000 8 38 8 4 12 256 4096 dynamic
16384 4 web 3264 816 400 128 4000 16 153 16 8 24 256 4096 dynamic
16384 4 shared 5696 1424 400 128 4000 16 102 16 8 24 256 4096 dynamic
16384 4 db 9792 2048 400 128 4000 16 38 16 8 24 256 4096 dynamic
16384 256 web 3264 816 400 128 4000 64 153 153 153 153 256 4096 dynamic
16384 256 shared 5696 1424 400 128 4000 64 102 102 102 102 256 4096 dynamic
16384 256 db 9792 2048 400 128 4000 64 38 38 38 38 256 4096 dynamic
524288 1 web 104832 2048 430 128 4000 8 400 4 2 6 256 4096 dynamic
524288 1 shared 183488 2048 430 128 4000 8 400 4 2 6 256 4096 dynamic
524288 1 db 314560 2048 430 128 4000 8 400 4 2 6 256 4096 dynamic
524288 2 web 104832 2048 430 128 4000 8 400 8 4 12 256 4096 dynamic
524288 2 shared 183488 2048 430 128 4000 8 400 8 4 12 256 4096 dynamic
524288 2 db 314560 2048 430 128 4000 8 400 8 4 12 256 4096 dynamic
524288 4 web 104832 2048 430 128 4000 16 400 16 8 24 256 4096 dynamic
524288 4 shared 183488 2048 430 128 4000 16 400 16 8 24 256 4096 dynamic
524288 4 db 314560 2048 430 128 4000 16 400 16 8 24 256 4096 dynamic
524288 256 web 104832 2048 430 128 4000 64 400 400 400 400 256 4096 dynamic
524288 256 shared 183488 2048 430 128 4000 64 400 400 400 400 256 4096 dynamic
524288 256 db 314560 2048 430 128 4000 64 400 400 400 400 256 4096 dynamic
`

func TestDetectNilCPUsFunc(t *testing.T) {
	mem := func(string) ([]byte, error) { return []byte("MemTotal: 2048000 kB\n"), nil }
	if _, c := Detect(mem, nil, 0, 0); c != 1 {
		t.Errorf("cpus = %d want 1", c)
	}
	if _, c := Detect(mem, nil, 0, 6); c != 6 {
		t.Errorf("override cpus = %d want 6", c)
	}
}
