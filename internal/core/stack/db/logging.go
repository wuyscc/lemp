package db

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Logging reports effective values. A nil field means the server does not
// expose the corresponding variable.
type Logging struct {
	SlowEnabled      *bool    `json:"slow_enabled"`
	SlowSeconds      *float64 `json:"slow_seconds"`
	BinlogEnabled    *bool    `json:"binlog_enabled"`
	BinlogExpiration *int64   `json:"binlog_expiration_seconds"`
	BinlogAutoPurge  *bool    `json:"binlog_auto_purge"`
}

type LoggingUpdate struct {
	SlowEnabled   *bool    `json:"slow_enabled,omitempty"`
	SlowSeconds   *float64 `json:"slow_seconds,omitempty"`
	BinlogEnabled *bool    `json:"binlog_enabled,omitempty"`
	BinlogDays    *int64   `json:"binlog_days,omitempty"`
}

func (u LoggingUpdate) Validate() error {
	switch {
	case u.SlowEnabled == nil && u.SlowSeconds == nil && u.BinlogEnabled == nil && u.BinlogDays == nil:
		return errors.New("select a setting to update")
	case u.SlowSeconds != nil && (math.IsNaN(*u.SlowSeconds) || *u.SlowSeconds < 0 || *u.SlowSeconds > 3600):
		return errors.New("slow query threshold must be between 0 and 3600 seconds")
	case u.BinlogDays != nil && (*u.BinlogDays < 0 || *u.BinlogDays > 99):
		return errors.New("binary log retention must be between 0 and 99 days")
	default:
		return nil
	}
}

type loggingVariables map[string]string

func (s Server) loggingVariables(ctx context.Context) (loggingVariables, error) {
	out, err := s.query(ctx, `SHOW GLOBAL VARIABLES WHERE Variable_name IN
		('log_slow_query','slow_query_log','log_slow_query_time','long_query_time',
		'log_bin','binlog_expire_logs_seconds','binlog_expire_logs_auto_purge');`)
	if err != nil {
		return nil, fmt.Errorf("read database logging variables: %w", err)
	}
	vars := make(loggingVariables)
	for line := range strings.SplitSeq(string(out), "\n") {
		if name, value, ok := strings.Cut(line, "\t"); ok {
			vars[strings.ToLower(name)] = strings.TrimSpace(value)
		}
	}
	return vars, nil
}

func (v loggingVariables) name(names ...string) string {
	for _, name := range names {
		if _, ok := v[name]; ok {
			return name
		}
	}
	return ""
}

func (v loggingVariables) info() Logging {
	toBool := func(name string) *bool {
		switch v[name] {
		case "ON", "1":
			on := true
			return &on
		case "OFF", "0":
			off := false
			return &off
		default:
			return nil
		}
	}
	info := Logging{
		SlowEnabled:     toBool(v.name("log_slow_query", "slow_query_log")),
		BinlogEnabled:   toBool("log_bin"),
		BinlogAutoPurge: toBool("binlog_expire_logs_auto_purge"),
	}
	if f, err := strconv.ParseFloat(v[v.name("log_slow_query_time", "long_query_time")], 64); err == nil {
		info.SlowSeconds = &f
	}
	if seconds, err := strconv.ParseInt(v["binlog_expire_logs_seconds"], 10, 64); err == nil {
		info.BinlogExpiration = &seconds
	}
	return info
}

func (s Server) Logging(ctx context.Context) (Logging, error) {
	vars, err := s.loggingVariables(ctx)
	return vars.info(), err
}

const loggingHeader = "# Managed by meow database logging\n[mysqld]\n"

var loggingOption = regexp.MustCompile(`^(slow_query_log|log_slow_query|long_query_time|log_slow_query_time|binlog_expire_logs_seconds|binlog_expire_logs_auto_purge)=[0-9]+(?:\.[0-9]+)?$`)

func readLoggingOptions(path string) (map[string]string, error) {
	options := make(map[string]string)
	body, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return options, nil
	}
	if err != nil {
		return nil, err
	}
	content, ok := strings.CutPrefix(string(body), loggingHeader)
	if !ok {
		return nil, errors.New("database logging option file is managed outside Meow")
	}
	if content == "" {
		return options, nil
	}
	for line := range strings.SplitSeq(strings.TrimSuffix(content, "\n"), "\n") {
		switch {
		case line == "log_bin" || line == "skip-log-bin":
			options["log_bin"] = line
		case loggingOption.MatchString(line):
			name, _, _ := strings.Cut(line, "=")
			options[name] = line
		default:
			return nil, errors.New("database logging option file was edited outside Meow")
		}
	}
	return options, nil
}

func loggingChanges(v loggingVariables, u LoggingUpdate) (map[string]string, error) {
	changes := make(map[string]string)
	if u.SlowEnabled != nil {
		changes[v.name("log_slow_query", "slow_query_log")] = boolOption(*u.SlowEnabled)
	}
	if u.SlowSeconds != nil {
		changes[v.name("log_slow_query_time", "long_query_time")] = strconv.FormatFloat(*u.SlowSeconds, 'f', 6, 64)
	}
	if u.BinlogEnabled != nil {
		changes[v.name("log_bin")] = boolOption(*u.BinlogEnabled)
	}
	if u.BinlogDays != nil {
		changes[v.name("binlog_expire_logs_seconds")] = strconv.FormatInt(*u.BinlogDays*86400, 10)
		if *u.BinlogDays > 0 && v.name("binlog_expire_logs_auto_purge") != "" {
			changes["binlog_expire_logs_auto_purge"] = "1"
		}
	}
	if _, unsupported := changes[""]; unsupported {
		return nil, errors.New("the database server does not support one or more selected logging settings")
	}
	return changes, nil
}

func boolOption(on bool) string {
	if on {
		return "1"
	}
	return "0"
}

func (v loggingVariables) matches(changes map[string]string) bool {
	for name, wanted := range changes {
		actual := v[name]
		switch actual {
		case "ON":
			actual = "1"
		case "OFF":
			actual = "0"
		}
		a, aerr := strconv.ParseFloat(actual, 64)
		b, berr := strconv.ParseFloat(wanted, 64)
		if aerr != nil || berr != nil || a != b {
			return false
		}
	}
	return true
}

// LoggingChange identifies the option file and the restart dependency.
// The logging module derives the file contents and verification itself.
type LoggingChange struct {
	Path    string
	Txn     Snapshot
	Restart func(context.Context) error
}

// ApplyLogging persists only explicitly updated settings. Changes to log_bin
// require a restart. Runtime updates share the same lock and snapshot as tune.
func (s Server) ApplyLogging(ctx context.Context, change LoggingChange, update LoggingUpdate) (Logging, error) {
	if err := update.Validate(); err != nil {
		return Logging{}, err
	}
	ctx, release, err := change.Txn.Lock(ctx)
	if err != nil {
		return Logging{}, err
	}
	defer release()
	before, err := s.loggingVariables(ctx)
	if err != nil {
		return Logging{}, err
	}
	settings, err := loggingChanges(before, update)
	if err != nil {
		return Logging{}, err
	}
	if enabled, ok := settings["log_bin"]; ok && before.matches(map[string]string{"log_bin": enabled}) {
		delete(settings, "log_bin")
	}
	if len(settings) == 0 {
		return before.info(), nil
	}

	options, err := readLoggingOptions(change.Path)
	if err != nil {
		return Logging{}, err
	}
	for name, value := range settings {
		switch name {
		case "log_bin":
			if value == "0" {
				options[name] = "skip-log-bin"
			} else {
				// If we previously disabled binlogging, first try the original
				// defaults and option files so an existing basename is preserved.
				if options[name] == "skip-log-bin" {
					delete(options, name)
				} else {
					options[name] = "log_bin"
				}
			}
		case "log_slow_query", "slow_query_log":
			delete(options, "slow_query_log")
			delete(options, "log_slow_query")
			options[name] = name + "=" + value
		case "log_slow_query_time", "long_query_time":
			delete(options, "long_query_time")
			delete(options, "log_slow_query_time")
			options[name] = name + "=" + value
		default:
			options[name] = name + "=" + value
		}
	}
	render := func() []byte {
		var body strings.Builder
		body.WriteString(loggingHeader)
		for _, name := range slices.Sorted(maps.Keys(options)) {
			body.WriteString(options[name] + "\n")
		}
		return []byte(body.String())
	}
	var after loggingVariables
	config := ConfigChange{
		Path: change.Path, Txn: change.Txn, Restart: change.Restart, Body: render(),
		Probe: func(ctx context.Context) (bool, error) {
			var probeErr error
			after, probeErr = s.loggingVariables(ctx)
			return after.matches(settings), probeErr
		},
	}
	if enabled, restart := settings["log_bin"]; restart {
		err = ApplyConfig(ctx, config)
		// Some engines default to disabled. When removing our disable override
		// did not enable logging, explicitly enable it on that server.
		if rollback, failed := RolledBack(err); failed && rollback == nil && enabled == "1" && options["log_bin"] == "" &&
			after["log_bin"] == "OFF" && after.matches(withoutBinlog(settings)) {
			options["log_bin"] = "log_bin"
			config.Body = render()
			err = ApplyConfig(ctx, config)
		}
		return after.info(), err
	}

	previous := make(map[string]string, len(settings))
	for name := range settings {
		previous[name] = before[name]
	}
	err = applyVerifiedConfig(ctx, config,
		func(ctx context.Context) error { return s.setLoggingGlobals(ctx, settings) },
		func(ctx context.Context) error { return s.setLoggingGlobals(ctx, previous) },
		15*time.Second)
	if err != nil {
		return Logging{}, err
	}
	return after.info(), nil
}

func withoutBinlog(settings map[string]string) map[string]string {
	other := maps.Clone(settings)
	delete(other, "log_bin")
	return other
}

func (s Server) setLoggingGlobals(ctx context.Context, values map[string]string) error {
	var sql strings.Builder
	for _, name := range slices.Sorted(maps.Keys(values)) {
		value := values[name]
		switch value {
		case "ON", "OFF":
			value = boolOption(value == "ON")
		default:
			if value, err := strconv.ParseFloat(value, 64); err != nil || math.IsNaN(value) || math.IsInf(value, 0) {
				return fmt.Errorf("unexpected database variable value for %s", name)
			}
		}
		fmt.Fprintf(&sql, "SET GLOBAL %s = %s;\n", name, value)
	}
	_, err := s.query(ctx, sql.String())
	return err
}
