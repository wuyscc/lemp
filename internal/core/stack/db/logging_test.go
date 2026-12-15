package db

import (
	"context"
	"errors"
	"io"
	"os"
	"slices"
	"strings"
	"testing"

	"meow/internal/core/sys"
)

type loggingTestRunner struct {
	vars string
	run  func(string) error
}

func (r *loggingTestRunner) Run(_ context.Context, cmd sys.Cmd) (sys.Result, error) {
	b, err := io.ReadAll(cmd.Stdin)
	if err != nil {
		return sys.Result{}, err
	}
	if strings.HasPrefix(string(b), "SHOW GLOBAL VARIABLES") {
		return sys.Result{Stdout: []byte(r.vars)}, nil
	}
	return sys.Result{}, r.run(string(b))
}

func TestLoggingRestoresRuntimeAndFileOnPartialFailure(t *testing.T) {
	e := newConfirmEnv(t)
	original := loggingHeader + "slow_query_log=0\n"
	e.seed(original, 0600)
	var writes []string
	runner := &loggingTestRunner{
		vars: "slow_query_log\tOFF\nlong_query_time\t2.000000\n",
		run: func(sql string) error {
			writes = append(writes, sql)
			if len(writes) == 1 {
				return errors.New("runtime write failed")
			}
			return nil
		},
	}
	server := Server{Engine: "mysql", Runner: runner}
	_, err := server.ApplyLogging(context.Background(), e.loggingChange(ok), LoggingUpdate{
		SlowEnabled: new(true), SlowSeconds: new(float64(1.25)),
	})
	file, mode := e.file()
	if err == nil || file != original || mode != 0600 || len(e.restarts) != 0 {
		t.Fatalf("restore: error=%v file=%q mode=%v restarts=%v", err, file, mode, e.restarts)
	}
	if len(writes) != 2 || writes[1] != "SET GLOBAL long_query_time = 2.000000;\nSET GLOBAL slow_query_log = 0;\n" {
		t.Fatalf("runtime restore: %q", writes)
	}
}

func TestLoggingRestoresRuntimeWhenVerificationFails(t *testing.T) {
	e := newConfirmEnv(t)
	runner := &loggingTestRunner{vars: "slow_query_log\tOFF\n"}
	var writes []string
	runner.run = func(sql string) error {
		if !e.lockedElsewhere() {
			t.Error("live apply and rollback must hold the config lock")
		}
		writes = append(writes, sql)
		return nil
	}
	server := Server{Engine: "mysql", Runner: runner}
	_, err := server.ApplyLogging(t.Context(), e.loggingChange(ok), LoggingUpdate{SlowEnabled: new(true)})
	if rollbackErr, rolledBack := RolledBack(err); !rolledBack || rollbackErr != nil {
		t.Fatalf("expected successful rollback after failed probe, got %v", err)
	}
	if _, err := os.Stat(e.path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the new file survived rollback: %v", err)
	}
	if !slices.Equal(writes, []string{"SET GLOBAL slow_query_log = 1;\n", "SET GLOBAL slow_query_log = 0;\n"}) || len(e.restarts) != 0 {
		t.Fatalf("rollback writes %q, restarts %v", writes, e.restarts)
	}
}

func TestLoggingBinlogRestartsAndVerifies(t *testing.T) {
	e := newConfirmEnv(t)
	runner := &loggingTestRunner{vars: "log_bin\tON\n"}
	server := Server{Engine: "mysql", Runner: runner}
	change := e.loggingChange(func(_ int, _ context.Context) error {
		runner.vars = "log_bin\tOFF\n"
		return nil
	})
	result, err := server.ApplyLogging(context.Background(), change, LoggingUpdate{BinlogEnabled: new(false)})
	if err != nil || result.BinlogEnabled == nil || *result.BinlogEnabled || len(e.restarts) != 1 {
		t.Fatalf("disable: %+v, %v, restarts=%v", result, err, e.restarts)
	}
	if !strings.Contains(e.restarts[0].file, "skip-log-bin\n") || !e.restarts[0].locked {
		t.Fatalf("restart under binlog config: %+v", e.restarts[0])
	}
}

func (e *confirmEnv) loggingChange(restart func(int, context.Context) error) LoggingChange {
	c := e.change(restart, nil)
	return LoggingChange{Path: c.Path, Txn: c.Txn, Restart: c.Restart}
}
