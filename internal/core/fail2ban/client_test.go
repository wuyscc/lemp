package fail2ban

import (
	"context"
	"errors"
	"slices"
	"testing"

	"meow/internal/core/sys"
)

func TestChange(t *testing.T) {
	runner := sys.NewFake()
	runner.On("fail2ban-client status", sys.Result{Stdout: []byte("Jail list: sshd, nginx-http-auth")}, nil)
	client := Client{Runner: runner}
	ctx := context.Background()
	for _, address := range []string{"192.0.2.0/24", "example.com", "fe80::1%en0"} {
		if err := client.Change(ctx, "sshd", address, true); !errors.Is(err, ErrInvalid) {
			t.Fatalf("accepted %q: %v", address, err)
		}
	}
	if len(runner.Calls()) != 0 {
		t.Fatal("invalid addresses reached the runner")
	}
	if err := client.Change(ctx, "unknown", "192.0.2.1", true); !errors.Is(err, ErrInvalid) {
		t.Fatalf("unknown jail: %v", err)
	}
	if err := client.Change(ctx, "sshd", "2001:0db8::1", true); err != nil {
		t.Fatal(err)
	}
	if err := client.Change(ctx, "sshd", "2001:db8::1", false); err != nil {
		t.Fatal(err)
	}
	want := []string{"fail2ban-client status", "fail2ban-client status",
		"fail2ban-client set sshd banip 2001:db8::1", "fail2ban-client status",
		"fail2ban-client set sshd unbanip 2001:db8::1"}
	if !slices.Equal(runner.Lines(), want) {
		t.Fatalf("commands = %v", runner.Lines())
	}
}
