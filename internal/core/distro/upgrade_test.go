package distro

import (
	"context"
	"errors"
	"testing"

	"meow/internal/core/sys"
)

func TestPkgUpgrade(t *testing.T) {
	ctx := context.Background()
	const refresh = "apt-get -o DPkg::Lock::Timeout=300 -o APT::Update::Error-Mode=any update -qq"
	const upgrade = "env DEBIAN_FRONTEND=noninteractive apt-get -o DPkg::Lock::Timeout=300 upgrade -y --no-remove -o Dpkg::Options::=--force-confold"
	t.Run("debian", func(t *testing.T) {
		e := newEnv(t, "debian", "trixie")
		if err := e.d.PkgUpgrade(ctx); err != nil {
			t.Fatal(err)
		}
		eqLines(t, e.f.Lines(), []string{refresh, upgrade})
	})
	t.Run("debian refresh failure", func(t *testing.T) {
		e := newEnv(t, "debian", "trixie")
		e.f.On(refresh, sys.Result{}, errors.New("repository unavailable"))
		if err := e.d.PkgUpgrade(ctx); err == nil {
			t.Fatal("expected refresh failure")
		}
		eqLines(t, e.f.Lines(), []string{refresh})
	})
	t.Run("rhel", func(t *testing.T) {
		e := newEL(t, "rocky", 9)
		if err := e.d.PkgUpgrade(ctx); err != nil {
			t.Fatal(err)
		}
		eqLines(t, e.f.Lines(), []string{"dnf upgrade --refresh -y"})
	})
}
