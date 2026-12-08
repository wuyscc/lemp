package isolation

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"meow/internal/core/sys"
)

const (
	killAttempts = 20
	killPause    = 100 * time.Millisecond
)

// KillProcesses kills every process of the user of a site that is still being
// created, wherever the code run as that user has put them. It does nothing for
// a complete site, or if the account is not the one made for the site.
func (p Provisioner) KillProcesses(ctx context.Context, domain string) error {
	e, ok, err := RegistryAt(p.Root).Get(domain)
	if err != nil || !ok || e.State != StateProvisioning {
		return err
	}
	ours, err := p.ownsAccount(e) // false for UID 0
	if err != nil || !ours {
		return err
	}
	return p.killAll(ctx, e)
}

// killAll kills every process of e's user, which the caller has checked is the
// site's own account with UID e.UID. PHP-FPM workers may take a moment to go
// after a reload, so it tries for a while before it gives up.
func (p Provisioner) killAll(ctx context.Context, e Entry) error {
	if e.UID <= 0 {
		return fmt.Errorf("user %s has UID %d", e.User, e.UID)
	}
	// kill -1 as the user reaches all its processes at once, so none can fork
	// out of the way. It checks the UID itself: as root it would end the host.
	kill := sys.Cmd{
		Name: "sh",
		Args: []string{"-c", `[ "$(id -u)" = "$1" ] && kill -9 -1`, "sh", strconv.Itoa(e.UID)},
		User: e.User,
	}
	var left []int
	for range killAttempts {
		// The processes can stop or kill the one sent after them.
		attempt, cancel := context.WithTimeout(ctx, 5*time.Second)
		_, err := p.Runner.Run(attempt, kill)
		cancel()
		var exit *sys.ExitError // also when there was nothing to kill
		if err != nil && !errors.As(err, &exit) && !errors.Is(err, context.DeadlineExceeded) {
			return err
		}
		if left, err = p.processes(e.UID); err != nil || len(left) == 0 {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(killPause):
		}
	}
	return fmt.Errorf("user %s still has running processes (PIDs %v)", e.User, left)
}

// processes lists the running processes of uid.
func (p Provisioner) processes(uid int) ([]int, error) {
	proc := sys.NewRoot(p.Root).Path("proc")
	entries, err := os.ReadDir(proc)
	if errors.Is(err, fs.ErrNotExist) && p.Root != "" { // a test root
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var pids []int
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}
		status, err := os.ReadFile(proc + "/" + entry.Name() + "/status")
		if err != nil { // it has exited
			continue
		}
		if runsAs(string(status), strconv.Itoa(uid)) {
			pids = append(pids, pid)
		}
	}
	return pids, nil
}

// runsAs reports whether a /proc status file is of a running process of uid.
func runsAs(status, uid string) bool {
	var mine, zombie bool
	threads := 1
	for _, line := range strings.Split(status, "\n") {
		key, value, _ := strings.Cut(line, ":")
		switch fields := strings.Fields(value); {
		case key == "Uid":
			mine = slices.Contains(fields, uid)
		case key == "State" && len(fields) > 0:
			zombie = fields[0] == "Z" || fields[0] == "X"
		case key == "Threads" && len(fields) > 0:
			threads, _ = strconv.Atoi(fields[0])
		}
	}
	// A dead main thread can leave others running.
	return mine && (!zombie || threads > 1)
}
