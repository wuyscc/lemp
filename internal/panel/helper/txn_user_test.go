package helper

import (
	"context"
	"testing"

	"meow/internal/core/sys"
)

// An Env here would stop sys.Exec from giving the account its HOME and USER.
func TestHelperTxnLeavesUserCommandEnv(t *testing.T) {
	fake := sys.NewFake()
	h := helperTxn{s: &Server{cfg: Config{Runner: fake}}}
	if _, err := h.Run(context.Background(), sys.Cmd{Name: "true", User: "s_a"}); err != nil {
		t.Fatal(err)
	}
	got := fake.Calls()[0]
	if got.User != "s_a" || got.Env != nil {
		t.Errorf("user = %q env = %q", got.User, got.Env)
	}
}
