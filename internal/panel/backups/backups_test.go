package backups

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"meow/internal/core/secrets"
	"meow/internal/panel/helper/rpc"
	"meow/internal/panel/store"
)

type stubHelper struct{}

func (stubHelper) Call(context.Context, string, any, any) error { return nil }

func openTestBackups(t *testing.T) (*Backups, *secrets.Sealer) {
	t.Helper()
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	sealer := &secrets.Sealer{Path: filepath.Join(dir, "backup.key")}
	return NewBackups(db, rpc.NewClientWithCaller(stubHelper{}), sealer, time.Now), sealer
}

func TestBackupEncryptedNeedsKey(t *testing.T) {
	bk, _ := openTestBackups(t)
	b := NewBackups(bk.db, rpc.NewClientWithCaller(stubHelper{}), nil, time.Now)
	if _, err := b.seal("x"); !errors.Is(err, errNoKey) {
		t.Fatal(err)
	}
	// A wrongly protected key file is refused.
	p := t.TempDir() + "/k"
	os.WriteFile(p, make([]byte, 32), 0o644)
	if _, err := NewBackups(bk.db, rpc.NewClientWithCaller(stubHelper{}), &secrets.Sealer{Path: p}, time.Now).seal("x"); err == nil {
		t.Fatal("accepted a world-readable key")
	}
}

func TestBackupsLegacyFallback(t *testing.T) {
	bk, sealer := openTestBackups(t)
	sealed, err := sealer.Seal([]byte("legacy-target-pass"))
	if err != nil {
		t.Fatal(err)
	}
	got, err := bk.open(sealed)
	if err != nil || got != "legacy-target-pass" {
		t.Fatalf("got=%q err=%v", got, err)
	}
}

func TestTargetSpecSwitchAuth(t *testing.T) {
	bk, _ := openTestBackups(t)
	tg, err := bk.CreateTarget(TargetInput{
		Name:    "nas2",
		Type:    rpc.TargetSFTP,
		Config:  rpc.TargetSpec{Host: "sftp.example.com", Port: 22, User: "u", Dir: "/backups", HostKey: "SHA256:abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQ"},
		Secrets: rpc.TargetSecrets{Password: "pw"},
	})
	if err != nil {
		t.Fatal(err)
	}
	// Switching an sftp target from password to key drops the password.
	if _, err := bk.UpdateTarget(tg.ID, TargetInput{
		Name:    "nas2",
		Type:    rpc.TargetSFTP,
		Config:  rpc.TargetSpec{Host: "sftp.example.com", Port: 22, User: "u", Dir: "/backups", HostKey: "SHA256:abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQ"},
		Secrets: rpc.TargetSecrets{PrivateKey: "-----BEGIN OPENSSH PRIVATE KEY-----\nabc\n"},
	}); err != nil {
		t.Fatal(err)
	}
	spec, err := bk.targetSpec(tg.ID)
	if err != nil || spec.Password != "" || !strings.HasPrefix(spec.PrivateKey, "-----BEGIN") {
		t.Fatalf("spec %+v %v", spec, err)
	}
}
