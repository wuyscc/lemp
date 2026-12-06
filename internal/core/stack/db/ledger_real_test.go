package db

// Cross-process check of the ledger's directory flock on a real Linux
// filesystem: several processes (this test binary re-executed) and
// goroutines with their own Ledger race read-modify-writes on one file. It
// runs only with MEOW_REAL_LEDGER=1 (tests/real/run.sh sets it inside the
// database containers).

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"
)

const (
	raceProcs   = 6
	racePerProc = 40
	raceSeeds   = 20
)

// raceWork is one racer: racePerProc adds of "<id>_<j>", and racer 0 also
// removes every seed. locked=false bypasses the ledger (the control run).
func raceWork(path, id string, locked bool) error {
	l := &Ledger{Path: path}
	for j := 0; j < racePerProc; j++ {
		change := func(o *Owned) {
			time.Sleep(time.Millisecond) // widen the read-modify-write window
			o.Add(&o.DBs, fmt.Sprintf("%s_%d", id, j))
			if id == "p0" && j < raceSeeds {
				o.Remove(&o.DBs, fmt.Sprintf("seed_%d", j))
			}
		}
		if locked {
			if err := l.Update(change); err != nil {
				return err
			}
			continue
		}
		o, err := LoadOwned(path)
		if err != nil {
			return err
		}
		change(&o)
		if err := SaveOwned(path, o); err != nil {
			return err
		}
	}
	return nil
}

// TestRealLedgerChild is the body of one racing process.
func TestRealLedgerChild(t *testing.T) {
	path := os.Getenv("MEOW_LEDGER_CHILD")
	if path == "" {
		t.Skip("only run as a child of TestRealLedgerRace")
	}
	if err := raceWork(path, os.Getenv("MEOW_LEDGER_ID"), os.Getenv("MEOW_LEDGER_LOCKED") == "1"); err != nil {
		t.Fatal(err)
	}
}

// race runs raceProcs processes plus two goroutines in this process and
// returns how many of the expected entries are missing and how many seeds
// came back.
func race(t *testing.T, locked bool) (missing, resurrected int) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "db-owned.json")
	seed := Owned{DBs: []string{}, Users: []string{}}
	for i := 0; i < raceSeeds; i++ {
		seed.DBs = append(seed.DBs, "seed_"+strconv.Itoa(i))
	}
	if err := SaveOwned(path, seed); err != nil {
		t.Fatal(err)
	}
	var cmds []*exec.Cmd
	for i := 0; i < raceProcs; i++ {
		c := exec.Command(os.Args[0], "-test.run", "^TestRealLedgerChild$", "-test.count=1")
		c.Env = append(os.Environ(), "MEOW_LEDGER_CHILD="+path, "MEOW_LEDGER_ID=p"+strconv.Itoa(i),
			"MEOW_LEDGER_LOCKED="+map[bool]string{true: "1", false: "0"}[locked])
		if err := c.Start(); err != nil {
			t.Fatal(err)
		}
		cmds = append(cmds, c)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for _, id := range []string{"g0", "g1"} {
		wg.Add(1)
		go func() { defer wg.Done(); errs <- raceWork(path, id, locked) }()
	}
	for _, c := range cmds {
		if err := c.Wait(); err != nil {
			t.Fatalf("child: %v", err)
		}
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	o, err := LoadOwned(path)
	if err != nil {
		t.Fatal(err)
	}
	ids := []string{"g0", "g1"}
	for i := 0; i < raceProcs; i++ {
		ids = append(ids, "p"+strconv.Itoa(i))
	}
	for _, id := range ids {
		for j := 0; j < racePerProc; j++ {
			if !slices.Contains(o.DBs, fmt.Sprintf("%s_%d", id, j)) {
				missing++
			}
		}
	}
	for _, d := range o.DBs {
		if len(d) > 5 && d[:5] == "seed_" {
			resurrected++
		}
	}
	if left, _ := filepath.Glob(filepath.Join(filepath.Dir(path), ".db-owned.json.tmp-*")); len(left) != 0 {
		t.Fatalf("temp files left: %v", left)
	}
	return missing, resurrected
}

func TestRealLedgerRace(t *testing.T) {
	if os.Getenv("MEOW_REAL_LEDGER") != "1" {
		t.Skip("set MEOW_REAL_LEDGER=1 to race the ledger across processes")
	}
	// Control: without the lock the same race loses entries, so the check
	// below can see a broken lock.
	if m, r := race(t, false); m == 0 && r == 0 {
		t.Fatal("control run without the lock lost nothing: the race is too weak to test the lock")
	} else {
		t.Logf("without the lock: %d of %d entries lost, %d removed seeds back", m, (raceProcs+2)*racePerProc, r)
	}
	if m, r := race(t, true); m != 0 || r != 0 {
		t.Fatalf("with the lock: %d entries lost, %d removed seeds back", m, r)
	}
}
