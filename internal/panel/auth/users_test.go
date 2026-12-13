package auth

import (
	"context"
	"errors"
	"testing"
	"time"
)

func mustCreate(t *testing.T, s *Service, name string, role Role) *ManagedUser {
	t.Helper()
	u, gen, err := s.CreateUser(name, "a-long-password", role)
	if err != nil || gen != "" {
		t.Fatalf("create %s: %v", name, err)
	}
	return u
}

func TestCreateUser(t *testing.T) {
	s, now := newSvc(t)
	u := mustCreate(t, s, "carol", RoleOperator)
	if u.Username != "carol" || u.Role != RoleOperator || !u.MustChange || u.Disabled || !u.CreatedAt.Equal(now.UTC()) {
		t.Fatalf("created = %+v", u)
	}
	if _, _, err := s.CreateUser("carol", "a-long-password", RoleViewer); !errors.Is(err, ErrUsernameTaken) {
		t.Fatalf("duplicate: %v", err)
	}
	if _, _, err := s.CreateUser("dave", "short", RoleViewer); err == nil {
		t.Fatal("short password accepted")
	}
	if _, _, err := s.CreateUser("dave", "a-long-password", Role("root")); !errors.Is(err, ErrInvalidRole) {
		t.Fatalf("bad role: %v", err)
	}
	_, gen, err := s.CreateUser("erin", "", RoleViewer)
	if err != nil || len(gen) < 12 {
		t.Fatalf("generated password: %q %v", gen, err)
	}
	if _, _, err := login(s, "erin", "1.1.1.1", gen); err != nil {
		t.Fatalf("login with generated password: %v", err)
	}
	if _, u2, err := login(s, "carol", "1.1.1.1", "a-long-password"); err != nil || !u2.MustChange {
		t.Fatalf("login: %v %+v", err, u2)
	}
	list, err := s.ListUsers()
	if err != nil || len(list) != 2 || list[0].Username != "carol" {
		t.Fatalf("list = %+v, %v", list, err)
	}
}

func TestLastEnabledAdminGuard(t *testing.T) {
	s, _ := newSvc(t)
	ctx := context.Background()
	a := mustCreate(t, s, "alice", RoleAdmin)
	b := mustCreate(t, s, "bob", RoleAdmin)
	op := mustCreate(t, s, "olga", RoleOperator)

	// With two admins one can be disabled; then the other is the last.
	if err := s.SetDisabled(ctx, op.ID, b.ID, true); err != nil {
		t.Fatal(err)
	}
	if err := s.SetRole(a.ID, RoleViewer); !errors.Is(err, ErrLastAdmin) {
		t.Fatalf("demote last admin: %v", err)
	}
	if err := s.SetDisabled(ctx, op.ID, a.ID, true); !errors.Is(err, ErrLastAdmin) {
		t.Fatalf("disable last admin: %v", err)
	}
	if err := s.DeleteUser(op.ID, a.ID); !errors.Is(err, ErrLastAdmin) {
		t.Fatalf("delete last admin: %v", err)
	}
	// A disabled admin can be demoted or deleted freely.
	if err := s.SetRole(b.ID, RoleViewer); err != nil {
		t.Fatalf("demote disabled admin: %v", err)
	}
	if err := s.SetDisabled(ctx, op.ID, b.ID, false); err != nil {
		t.Fatal(err)
	}
	if err := s.SetRole(b.ID, RoleAdmin); err != nil {
		t.Fatal(err)
	}
	// Two enabled admins again: alice may demote herself.
	if err := s.SetRole(a.ID, RoleOperator); err != nil {
		t.Fatalf("self demote with another admin: %v", err)
	}
	if err := s.SetRole(999, RoleViewer); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing user: %v", err)
	}
}

func TestNoSelfDeleteOrDisable(t *testing.T) {
	s, _ := newSvc(t)
	ctx := context.Background()
	a := mustCreate(t, s, "alice", RoleAdmin)
	mustCreate(t, s, "bob", RoleAdmin)
	if err := s.SetDisabled(ctx, a.ID, a.ID, true); !errors.Is(err, ErrOwnAccount) {
		t.Fatalf("self disable: %v", err)
	}
	if err := s.DeleteUser(a.ID, a.ID); !errors.Is(err, ErrOwnAccount) {
		t.Fatalf("self delete: %v", err)
	}
	if _, err := s.ResetUserPassword(ctx, a.ID, a.ID, ""); !errors.Is(err, ErrOwnAccount) {
		t.Fatalf("self reset: %v", err)
	}
}

func TestDisabledUserIsLockedOut(t *testing.T) {
	s, _ := newSvc(t)
	ctx := context.Background()
	admin := mustCreate(t, s, "alice", RoleAdmin)
	u := mustCreate(t, s, "carol", RoleOperator)
	sess, _, err := login(s, "carol", "1.1.1.1", "a-long-password")
	if err != nil {
		t.Fatal(err)
	}
	plain, _, err := s.CreateToken(u.ID, "ci", ScopeWrite, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetDisabled(ctx, admin.ID, u.ID, true); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Session(sess); !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("session after disable: %v", err)
	}
	if _, _, err := s.TokenAuth(plain); !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("token after disable: %v", err)
	}
	if _, _, err := login(s, "carol", "1.1.1.2", "a-long-password"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("login while disabled: %v", err)
	}
	// Re-enabling allows login again; the revoked token stays revoked.
	if err := s.SetDisabled(ctx, admin.ID, u.ID, false); err != nil {
		t.Fatal(err)
	}
	if _, _, err := login(s, "carol", "1.1.1.3", "a-long-password"); err != nil {
		t.Fatalf("login after enable: %v", err)
	}
	if _, _, err := s.TokenAuth(plain); !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("token came back: %v", err)
	}
}

func TestDeleteUser(t *testing.T) {
	s, _ := newSvc(t)
	admin := mustCreate(t, s, "alice", RoleAdmin)
	u := mustCreate(t, s, "carol", RoleViewer)
	if _, _, err := login(s, "carol", "1.1.1.1", "a-long-password"); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteUser(admin.ID, u.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteUser(admin.ID, u.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second delete: %v", err)
	}
	if list, _ := s.ListUsers(); len(list) != 1 {
		t.Fatalf("list = %+v", list)
	}
}

func TestResetUserPassword(t *testing.T) {
	s, now := newSvc(t)
	ctx := context.Background()
	admin := mustCreate(t, s, "alice", RoleAdmin)
	u := mustCreate(t, s, "carol", RoleViewer)
	sess, _, err := login(s, "carol", "1.1.1.1", "a-long-password")
	if err != nil {
		t.Fatal(err)
	}
	pw, err := s.ResetUserPassword(ctx, admin.ID, u.ID, "")
	if err != nil || len(pw) < 12 {
		t.Fatalf("generated %q, %v", pw, err)
	}
	if _, err := s.Session(sess); !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("session survived the reset: %v", err)
	}
	*now = now.Add(time.Second)
	if _, got, err := login(s, "carol", "1.1.1.1", pw); err != nil || !got.MustChange {
		t.Fatalf("login with generated password: %v %+v", err, got)
	}
	if pw, err := s.ResetUserPassword(ctx, admin.ID, u.ID, "chosen-password"); err != nil || pw != "" {
		t.Fatalf("chosen password: %q %v", pw, err)
	}
	if _, err := s.ResetUserPassword(ctx, admin.ID, 999, ""); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing user: %v", err)
	}
}
