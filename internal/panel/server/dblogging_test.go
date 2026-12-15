package server

import (
	"testing"

	"meow/internal/core/stack/db"
	"meow/internal/panel/helper/rpc"
)

func TestDatabaseLoggingRoutes(t *testing.T) {
	const path = "/api/v1/db-server/logging"
	env := newDBEnv(t)
	env.h.on = func(action string, args any) (any, bool) {
		switch action {
		case rpc.ActionDBLoggingGet:
			return db.Logging{SlowEnabled: new(true), SlowSeconds: new(float64(2))}, true
		case rpc.ActionDBLoggingSet:
			update := args.(db.LoggingUpdate)
			if update.SlowSeconds == nil || *update.SlowSeconds != 1.5 || update.BinlogEnabled != nil {
				t.Fatalf("unexpected helper update: %+v", update)
			}
			return db.Logging{SlowEnabled: new(true), SlowSeconds: update.SlowSeconds}, true
		}
		return nil, false
	}
	if code, out := env.req(t, "GET", path, nil); code != 200 || out["data"].(map[string]any)["slow_seconds"] != float64(2) {
		t.Fatalf("GET logging: %d %v", code, out)
	}
	if code, out := env.req(t, "PUT", path, map[string]any{"slow_seconds": 1.5}); code != 200 || out["data"].(map[string]any)["slow_seconds"] != 1.5 {
		t.Fatalf("PUT logging: %d %v", code, out)
	}
	if code, _ := env.req(t, "PUT", path, map[string]any{"binlog_days": 100}); code != 422 {
		t.Fatalf("invalid retention: %d", code)
	}
	if code, _ := env.req(t, "PUT", path, map[string]any{"slow_seconds": 1.5, "log_bin_basename": "/tmp/test"}); code != 400 {
		t.Fatalf("unknown setting: %d", code)
	}

	app := roleApp(t)
	for _, role := range []string{"operator", "viewer"} {
		res, _ := do(t, app, "PUT", path, `{"binlog_days":1}`, roleLogin(t, app, role), true)
		if res.StatusCode != 403 {
			t.Fatalf("%s can change database logging: %d", role, res.StatusCode)
		}
	}
}
