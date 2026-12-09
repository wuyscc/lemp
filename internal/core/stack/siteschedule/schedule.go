// Package siteschedule manages cron.d schedules created for sites.
package siteschedule

import (
	_ "embed"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"syscall"
	"text/template"

	"meow/internal/core/sys"
	"meow/internal/core/txn"
)

const (
	Dir = "/etc/cron.d"

	PHP     = "php"
	Artisan = "artisan"
)

type Entry struct {
	Schedule string `json:"schedule"`
	Kind     string `json:"kind"`
	Script   string `json:"script,omitempty"`
	Enabled  bool   `json:"enabled"`
}

// Command renders the command for a validated panel schedule.
func Command(phpBin, codeDir string, e Entry) string {
	if phpBin == "" {
		phpBin = "php"
	}
	if e.Kind == Artisan {
		return phpBin + " " + path.Join(codeDir, "artisan") + " schedule:run"
	}
	return phpBin + " " + path.Join(codeDir, e.Script)
}

// Store manages schedules in a trusted cron.d directory.
type Store struct{ Dir string }

func At(root string) Store { return Store{Dir: sys.NewRoot(root).Path(Dir)} }

// PanelFile uses underscores for dots because cron.d rejects dots in filenames.
func PanelFile(domain string) string { return "lemp-" + strings.ReplaceAll(domain, ".", "_") }

func laravelFile(domain string) string { return "meow-lemp-" + strings.ReplaceAll(domain, ".", "-") }

//go:embed cron.tmpl
var panelTemplateText string

var panelTemplate = template.Must(template.New("cron").Parse(panelTemplateText))

// PanelChange replaces or removes a panel-owned schedule using the resolved
// site's account, code directory and selected PHP binary.
func (s Store) PanelChange(domain, user, codeDir, phpBin string, entries []Entry) txn.Step {
	step, err := s.panelStep(domain, user, codeDir, phpBin, entries)
	return func() (undo func() error, changed bool, result error) {
		if err != nil {
			return nil, false, err
		}
		result = s.withLock(func() error {
			var err error
			undo, changed, err = step()
			return err
		})
		return undo, changed, result
	}
}

func (s Store) panelStep(domain, user, codeDir, phpBin string, entries []Entry) (txn.Step, error) {
	base := PanelFile(domain)
	if len(entries) == 0 {
		return txn.RootRemove(s.Dir, base), nil
	}
	type line struct {
		Enabled           bool
		Schedule, Command string
	}
	lines := make([]line, 0, len(entries))
	for _, e := range entries {
		lines = append(lines, line{e.Enabled, e.Schedule, Command(phpBin, codeDir, e)})
	}
	var conf strings.Builder
	if err := panelTemplate.Execute(&conf, struct {
		Domain, User string
		Entries      []line
	}{domain, user, lines}); err != nil {
		return nil, err
	}
	return txn.RootPut(s.Dir, base, conf.String(), 0o644, -1), nil
}

// WriteLaravel installs the scheduler with the PHP binary chosen at site creation.
func (s Store) WriteLaravel(domain, user, codeDir, phpBin string) (string, error) {
	if err := os.MkdirAll(s.Dir, 0o755); err != nil {
		return "", err
	}
	base := laravelFile(domain)
	file := filepath.Join(s.Dir, base)
	err := s.withLock(func() error {
		exists, ours, err := laravelOwner(file, codeDir)
		if err != nil {
			return err
		}
		if exists && !ours {
			return fmt.Errorf("scheduler file %s already belongs to another schedule", file)
		}
		line := fmt.Sprintf("* * * * * %s cd %s && %s artisan schedule:run >> /dev/null 2>&1\n", user, codeDir, phpBin)
		_, _, err = txn.RootPut(s.Dir, base, line, 0o644, -1)()
		return err
	})
	return file, err
}

// RemoveLaravel removes the Laravel scheduler for an aborted install.
func (s Store) RemoveLaravel(domain, codeDir string) error {
	base := laravelFile(domain)
	return s.withLock(func() error {
		_, ours, err := laravelOwner(filepath.Join(s.Dir, base), codeDir)
		if err != nil || !ours {
			return err
		}
		_, _, err = txn.RootRemove(s.Dir, base)()
		return err
	})
}

// Retire includes the site's schedules in the caller's removal transaction.
// It holds the directory lock through commit or rollback so another writer
// cannot claim a schedule filename while the file is temporarily absent.
func (s Store) Retire(domain, codeDir string, apply func([]string) error) error {
	return s.withLock(func() error {
		laravel := filepath.Join(s.Dir, laravelFile(domain))
		_, ours, err := laravelOwner(laravel, codeDir)
		if err != nil {
			return err
		}
		var files []string
		if ours {
			files = append(files, laravel)
		}
		return apply(append(files, filepath.Join(s.Dir, PanelFile(domain))))
	})
}

// Domains that differ only in dots and dashes share the Laravel filename.
// Compare the command's working directory before changing an existing file.
func laravelOwner(file, codeDir string) (exists, ours bool, err error) {
	fi, err := os.Lstat(file)
	if errors.Is(err, fs.ErrNotExist) {
		return false, false, nil
	}
	if err != nil {
		return false, false, err
	}
	if !fi.Mode().IsRegular() {
		return true, false, txn.ErrNotRegular
	}
	body, err := os.ReadFile(file)
	if err != nil {
		return true, false, err
	}
	for line := range strings.SplitSeq(string(body), "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "#") && strings.Contains(line, " cd "+codeDir+" && ") {
			return true, true, nil
		}
	}
	return true, false, nil
}

func (s Store) withLock(fn func() error) error {
	dir, err := os.Open(s.Dir)
	if errors.Is(err, fs.ErrNotExist) {
		return fn()
	}
	if err != nil {
		return err
	}
	defer dir.Close()
	for {
		err = syscall.Flock(int(dir.Fd()), syscall.LOCK_EX)
		if !errors.Is(err, syscall.EINTR) {
			break
		}
	}
	if err != nil {
		return err
	}
	return fn()
}
