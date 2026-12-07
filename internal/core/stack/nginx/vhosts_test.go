package nginx

import (
	"strings"
	"testing"
)

func TestParseVhostHeader(t *testing.T) {
	cases := []struct {
		name string
		conf string
		want VhostHeader
	}{
		{"empty", "", VhostHeader{}},
		{"foreign", "server {\n    server_name a.test;\n}\n", VhostHeader{}},
		{"php", "# meow-lemp: type=php php=8.3\nserver {}\n", VhostHeader{Meow: true, Type: "php", PHP: "8.3"}},
		{"static_dash", "# meow-lemp: type=static php=-\nserver {}\n", VhostHeader{Meow: true, Type: "static"}},
		{"reordered", "# meow-lemp: php=8.2 type=laravel\n", VhostHeader{Meow: true, Type: "laravel", PHP: "8.2"}},
		{"bare_prefix", "# meow-lemp:\n", VhostHeader{Meow: true}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ParseVhostHeader(tc.conf); got != tc.want {
				t.Fatalf("ParseVhostHeader() = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestHasInsertRemoveInclude(t *testing.T) {
	base := "# meow-lemp: type=php php=8.3\nserver {\n    server_name a.test;\n    client_max_body_size 64m;\n    location / {\n        fastcgi_read_timeout 60s;\n    }\n}\n"

	if HasInclude(base, "/s/php.conf") {
		t.Fatal("expected HasInclude false initially")
	}

	got := InsertInclude(base, "/s/php.conf", "client_max_body_size", "fastcgi_read_timeout")
	if !HasInclude(got, "/s/php.conf") {
		t.Fatalf("expected HasInclude true after InsertInclude:\n%s", got)
	}
	if HasInclude(got, "/s/php") {
		t.Fatal("expected HasInclude false for prefix match")
	}
	if strings.Contains(got, "client_max_body_size") || strings.Contains(got, "fastcgi_read_timeout") {
		t.Fatalf("expected dropDirectives removed:\n%s", got)
	}
	lines := strings.Split(got, "\n")
	if lines[3] != "    include /s/php.conf;" {
		t.Fatalf("line 3 = %q, want include after server_name", lines[3])
	}

	// Idempotent when already included
	if again := InsertInclude(got, "/s/php.conf", "server_name"); again != got {
		t.Fatalf("expected InsertInclude to be idempotent, got:\n%s", again)
	}

	// RemoveInclude drops only matching targets and preserves trailing newline
	removed := RemoveInclude(got, "/s/php.conf", "/s/other.conf")
	if HasInclude(removed, "/s/php.conf") {
		t.Fatalf("expected include removed:\n%s", removed)
	}
	if !strings.HasSuffix(removed, "\n") {
		t.Fatalf("expected trailing newline preserved:\n%q", removed)
	}
}
