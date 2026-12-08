package site

import (
	"strings"
	"testing"
)

func TestPoolPaths(t *testing.T) {
	if got, want := PoolSockPath("/run/php", "8.3", "example.com"), "/run/php/php8.3-fpm-example.com.sock"; got != want {
		t.Errorf("PoolSockPath = %q, want %q", got, want)
	}
	if got, want := PoolConfPath("/etc/php/8.3/fpm/pool.d", "example.com"), "/etc/php/8.3/fpm/pool.d/example.com.conf"; got != want {
		t.Errorf("PoolConfPath = %q, want %q", got, want)
	}

	panelSpec := PoolSpec{
		SockName: func(phpVer, domain string) string {
			return "lemp-" + domain + "-php" + strings.ReplaceAll(phpVer, ".", "") + ".sock"
		},
		ConfName: func(domain string) string { return "lemp-" + domain + ".conf" },
	}
	if got, want := panelSpec.SockPath("/run/php", "8.3", "example.com"), "/run/php/lemp-example.com-php83.sock"; got != want {
		t.Errorf("panelSpec.SockPath = %q, want %q", got, want)
	}
	if got, want := panelSpec.ConfPath("/etc/php/8.3/fpm/pool.d", "example.com"), "/etc/php/8.3/fpm/pool.d/lemp-example.com.conf"; got != want {
		t.Errorf("panelSpec.ConfPath = %q, want %q", got, want)
	}
	if got, want := panelSpec.ConfFile("example.com"), "lemp-example.com.conf"; got != want {
		t.Errorf("panelSpec.ConfFile = %q, want %q", got, want)
	}

	var zero PoolSpec
	if got, want := zero.SockPath("/run/php", "8.2", "a.com"), "/run/php/php8.2-fpm-a.com.sock"; got != want {
		t.Errorf("zero.SockPath = %q, want %q", got, want)
	}
	if got, want := zero.ConfPath("/etc/php/8.2/fpm/pool.d", "a.com"), "/etc/php/8.2/fpm/pool.d/a.com.conf"; got != want {
		t.Errorf("zero.ConfPath = %q, want %q", got, want)
	}
}

func TestRenderPoolInstaller(t *testing.T) {
	got := RenderPool(PoolConfig{
		Domain:          "example.com",
		User:            "site_example_com",
		ListenUser:      "www-data",
		Sock:            "/run/php/php8.3-fpm-example.com.sock",
		PM:              "dynamic",
		MaxChildren:     5,
		StartServers:    2,
		MinSpareServers: 1,
		MaxSpareServers: 3,
		MaxRequests:     500,
	})
	want := `; Managed by meow-lemp
[example.com]
user = site_example_com
group = site_example_com
listen = /run/php/php8.3-fpm-example.com.sock
listen.owner = www-data
listen.group = www-data
listen.mode = 0660

pm = dynamic
pm.max_children = 5
pm.start_servers = 2
pm.min_spare_servers = 1
pm.max_spare_servers = 3
pm.max_requests = 500
`
	if got != want {
		t.Fatalf("RenderPool installer mismatch:\n--- got ---\n%s\n--- want ---\n%s", got, want)
	}
}

func TestRenderPoolPanelModes(t *testing.T) {
	cases := []struct {
		name string
		cfg  PoolConfig
		want string
	}{
		{
			name: "dynamic-defaults",
			cfg: PoolConfig{
				Header:      "; Managed by meow-panel; manual edits are overwritten.",
				Domain:      "example.com",
				User:        "www-data",
				Sock:        "/run/php/lemp-example.com-php83.sock",
				PM:          "dynamic",
				MaxChildren: 10,
				SiteDir:     "/var/www/example.com",
				SessionDir:  "/var/lib/lemp/sessions/example.com",
				Ini: []PoolIni{
					{Key: "max_execution_time", Value: "60"},
					{Key: "memory_limit", Value: "256M"},
				},
			},
			want: `; Managed by meow-panel; manual edits are overwritten.
[example.com]
user = www-data
group = www-data
listen = /run/php/lemp-example.com-php83.sock
listen.owner = www-data
listen.group = www-data
listen.mode = 0660

pm = dynamic
pm.max_children = 10
pm.start_servers = 2
pm.min_spare_servers = 1
pm.max_spare_servers = 5
pm.max_requests = 500

php_admin_value[open_basedir] = /var/www/example.com/:/tmp/:/var/lib/lemp/sessions/example.com/
php_admin_value[session.save_path] = /var/lib/lemp/sessions/example.com
php_value[max_execution_time] = 60
php_value[memory_limit] = 256M
`,
		},
		{
			name: "ondemand",
			cfg: PoolConfig{
				Header:      "; Managed by meow-panel; manual edits are overwritten.",
				Domain:      "example.com",
				User:        "nginx",
				Sock:        "/run/php/lemp-example.com-php83.sock",
				PM:          "ondemand",
				MaxChildren: 5,
			},
			want: `; Managed by meow-panel; manual edits are overwritten.
[example.com]
user = nginx
group = nginx
listen = /run/php/lemp-example.com-php83.sock
listen.owner = nginx
listen.group = nginx
listen.mode = 0660

pm = ondemand
pm.max_children = 5
pm.process_idle_timeout = 10s
pm.max_requests = 500
`,
		},
		{
			name: "static-session-only",
			cfg: PoolConfig{
				Domain:      "example.com",
				User:        "nginx",
				Sock:        "/run/php/php8.3-fpm-example.com.sock",
				PM:          "static",
				MaxChildren: 4,
				MaxRequests: 1000,
				SessionDir:  "/var/lib/lemp/sessions/example.com",
			},
			want: `; Managed by meow-lemp
[example.com]
user = nginx
group = nginx
listen = /run/php/php8.3-fpm-example.com.sock
listen.owner = nginx
listen.group = nginx
listen.mode = 0660

pm = static
pm.max_children = 4
pm.max_requests = 1000

php_admin_value[session.save_path] = /var/lib/lemp/sessions/example.com
`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := RenderPool(tc.cfg)
			if got != tc.want {
				t.Fatalf("mismatch:\n--- got ---\n%s\n--- want ---\n%s", got, tc.want)
			}
		})
	}
}
