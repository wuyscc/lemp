package siteschedule

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestLaravelScheduleCollisionPreservesOwner(t *testing.T) {
	store := Store{Dir: t.TempDir()}
	const owner, other = "a.b-c.com", "a-b.c.com"
	const ownerDir, otherDir = "/meow/a.b-c.com/public_html", "/meow/a-b.c.com/public_html"
	file, err := store.WriteLaravel(owner, "s_owner", ownerDir, "/usr/bin/php8.3")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.WriteLaravel(other, "s_other", otherDir, "/usr/bin/php8.5"); err == nil {
		t.Fatal("colliding Laravel schedule overwrote the existing schedule")
	}
	if err := store.RemoveLaravel(other, otherDir); err != nil {
		t.Fatal(err)
	}
	if err := store.Retire(other, otherDir, func(files []string) error {
		if !slices.Equal(files, []string{filepath.Join(store.Dir, "lemp-a-b_c_com")}) {
			t.Fatalf("other site's retirement files = %v", files)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.Retire(owner, ownerDir, func(files []string) error {
		if !slices.Equal(files, []string{file, filepath.Join(store.Dir, "lemp-a_b-c_com")}) {
			t.Fatalf("owner's retirement files = %v", files)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(file)
	if err != nil || !strings.Contains(string(data), "s_owner cd "+ownerDir+" && /usr/bin/php8.3 artisan schedule:run") {
		t.Fatalf("owner schedule = %q, %v", data, err)
	}
}
