// Package applog writes date-partitioned diagnostic logs.
package applog

import (
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"meow/internal/core/sys"
)

type dailyFile struct {
	dir string
	mu  sync.Mutex
	day string
}

func Path(dir string, now time.Time) string {
	return filepath.Join(dir, now.UTC().Format(time.DateOnly)+".log")
}

func (f *dailyFile) Write(p []byte) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	now := time.Now()
	day := now.UTC().Format(time.DateOnly)
	if f.day != day {
		if err := os.MkdirAll(filepath.Dir(f.dir), 0755); err != nil {
			return 0, err
		}
		if err := os.MkdirAll(f.dir, 0700); err != nil {
			return 0, err
		}
		prune(f.dir, now)
		f.day = day
	}
	file, err := os.OpenFile(Path(f.dir, now), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return 0, err
	}
	defer file.Close()
	return file.Write(p)
}

func prune(dir string, now time.Time) {
	cutoff := now.UTC().AddDate(0, 0, -6).Format(time.DateOnly)
	entries, _ := os.ReadDir(dir)
	for _, entry := range entries {
		date := strings.TrimSuffix(entry.Name(), ".log")
		_, err := time.Parse(time.DateOnly, date)
		if err == nil && date != entry.Name() && date < cutoff && entry.Type().IsRegular() {
			_ = os.Remove(filepath.Join(dir, entry.Name()))
		}
	}
}

func New(dir, component string) *zap.Logger {
	if dir == "" {
		return zap.NewNop()
	}
	config := zap.NewProductionEncoderConfig()
	config.EncodeTime = zapcore.ISO8601TimeEncoder
	return zap.New(zapcore.NewCore(zapcore.NewJSONEncoder(config), zapcore.AddSync(&dailyFile{dir: dir}), zap.InfoLevel)).With(zap.String("component", component))
}

// Keep secret-bearing lines out of the persistent service sink.
var sensitive = regexp.MustCompile("(?i)password|passwd|--pass|token|authorization|secret|credential|cookie|private.key|://[^ /]+@")

type serviceWriter struct{ logger *zap.Logger }

func (w serviceWriter) Write(p []byte) (int, error) {
	message := strings.TrimSpace(string(p))
	if sensitive.MatchString(message) {
		message = "[redacted diagnostic]"
	}
	w.logger.Info(message)
	return len(p), nil
}

func ServiceWriter(dir, component string) io.Writer {
	return serviceWriter{New(dir, component)}
}

// InstallRetention configures age-based cleanup for idle component logs.
func InstallRetention(root string) error {
	path := sys.NewRoot(root).Path("etc/tmpfiles.d/meow-lemp-logs.conf")
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return err
	}
	return sys.WriteFile(path, []byte(`# Managed by meow
e /var/log/meow-lemp/bootstrap - - - 7d
e /var/log/meow-lemp/cli - - - 7d
e /var/log/meow-lemp/panel - - - 7d
e /var/log/meow-lemp/helper - - - 7d
`), 0644)
}
