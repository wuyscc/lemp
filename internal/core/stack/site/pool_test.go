package site

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"meow/internal/core/isolation"
)

func testPoolServing(t *testing.T) Serving {
	t.Helper()
	base := t.TempDir()
	return Serving{
		Entry: isolation.Entry{
			Domain: "example.com",
			ID:     "0123abcd",
			User:   "s_example_com_0123abcd",
		},
		Paths: isolation.Paths{
			Code:     filepath.Join(base, "public_html"),
			Tmp:      filepath.Join(base, "tmp"),
			Sessions: filepath.Join(base, "sessions"),
			PHPLogs:  filepath.Join(base, "logs/php"),
			PHPIni:   filepath.Join(base, "conf.d/php.ini"),
		},
		Type:    "php",
		PHP:     "8.3",
		SockDir: "/run/php",
	}
}

func TestServingPoolDefaults(t *testing.T) {
	sv := testPoolServing(t)
	got, ignored, err := sv.Pool(nil)
	if err != nil {
		t.Fatalf("Pool(nil) error: %v", err)
	}
	if len(ignored) != 0 {
		t.Fatalf("ignored = %q, want empty", ignored)
	}
	want := `; Managed by meow-lemp
[meow-example.com]
user = s_example_com_0123abcd
group = s_example_com_0123abcd
listen = /run/php/meow-0123abcd-83.sock
listen.owner = s_example_com_0123abcd
listen.group = meow-web
listen.mode = 0660

pm = ondemand
pm.max_children = 5
pm.process_idle_timeout = 10s
pm.max_requests = 500

php_admin_value[open_basedir] = ` + sv.Paths.Code + `/:/` + sv.Paths.Tmp[1:] + `/:/` + sv.Paths.Sessions[1:] + `/
php_admin_value[session.save_path] = ` + sv.Paths.Sessions + `
php_admin_value[upload_tmp_dir] = ` + sv.Paths.Tmp + `
php_admin_value[sys_temp_dir] = ` + sv.Paths.Tmp + `
php_admin_value[soap.wsdl_cache_dir] = ` + sv.Paths.Tmp + `
php_admin_value[error_log] = ` + filepath.Join(sv.Paths.PHPLogs, "error.log") + `
php_admin_value[session.gc_probability] = 1
`
	if got != want {
		t.Fatalf("Pool(nil) mismatch:\n--- got ---\n%s\n--- want ---\n%s", got, want)
	}
}

func TestServingPoolTuningModes(t *testing.T) {
	sv := testPoolServing(t)
	baseTail := `
php_admin_value[open_basedir] = ` + sv.Paths.Code + `/:/` + sv.Paths.Tmp[1:] + `/:/` + sv.Paths.Sessions[1:] + `/
php_admin_value[session.save_path] = ` + sv.Paths.Sessions + `
php_admin_value[upload_tmp_dir] = ` + sv.Paths.Tmp + `
php_admin_value[sys_temp_dir] = ` + sv.Paths.Tmp + `
php_admin_value[soap.wsdl_cache_dir] = ` + sv.Paths.Tmp + `
php_admin_value[error_log] = ` + filepath.Join(sv.Paths.PHPLogs, "error.log") + `
php_admin_value[session.gc_probability] = 1
`
	cases := []struct {
		name   string
		tuning PoolTuning
		wantPM string
	}{
		{
			name:   "dynamic",
			tuning: PoolTuning{PM: "dynamic", MaxChildren: 10},
			wantPM: "pm = dynamic\npm.max_children = 10\npm.start_servers = 2\npm.min_spare_servers = 1\npm.max_spare_servers = 5\npm.max_requests = 500\n",
		},
		{
			name:   "ondemand",
			tuning: PoolTuning{PM: "ondemand", MaxChildren: 8},
			wantPM: "pm = ondemand\npm.max_children = 8\npm.process_idle_timeout = 10s\npm.max_requests = 500\n",
		},
		{
			name:   "static",
			tuning: PoolTuning{PM: "static", MaxChildren: 4},
			wantPM: "pm = static\npm.max_children = 4\npm.max_requests = 500\n",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, _, err := sv.Pool(&tc.tuning)
			if err != nil {
				t.Fatalf("Pool error: %v", err)
			}
			want := `; Managed by meow-panel; manual edits are overwritten.
[meow-example.com]
user = s_example_com_0123abcd
group = s_example_com_0123abcd
listen = /run/php/meow-0123abcd-83.sock
listen.owner = s_example_com_0123abcd
listen.group = meow-web
listen.mode = 0660

` + tc.wantPM + baseTail
			if got != want {
				t.Fatalf("mismatch:\n--- got ---\n%s\n--- want ---\n%s", got, want)
			}
		})
	}
}

func TestServingPoolIniMergingAndRoundTrip(t *testing.T) {
	sv := testPoolServing(t)
	if err := os.MkdirAll(filepath.Dir(sv.Paths.PHPIni), 0o755); err != nil {
		t.Fatal(err)
	}
	iniContent := "memory_limit = 128M\nupload_max_filesize = 64M\ndate.timezone = UTC\nopen_basedir = /\n"
	if err := os.WriteFile(sv.Paths.PHPIni, []byte(iniContent), 0o644); err != nil {
		t.Fatal(err)
	}

	tuning := &PoolTuning{
		PM:          "dynamic",
		MaxChildren: 12,
		Ini: []PoolIni{
			{Key: "memory_limit", Value: "256M"},
			{Key: "max_execution_time", Value: "60"},
			{Key: "open_basedir", Value: "/tmp"}, // invalid override, must be skipped
		},
	}
	got, ignored, err := sv.Pool(tuning)
	if err != nil {
		t.Fatalf("Pool error: %v", err)
	}
	if !slices.Equal(ignored, []string{"open_basedir = /"}) {
		t.Fatalf("ignored = %q, want [open_basedir = /]", ignored)
	}

	poolFile := filepath.Join(t.TempDir(), "meow-example.com.conf")
	if err := os.WriteFile(poolFile, []byte(got), 0o644); err != nil {
		t.Fatal(err)
	}
	roundTrip, err := readPoolTuning(poolFile, sv.Entry.Domain, false)
	if err != nil {
		t.Fatalf("readPoolTuning error: %v", err)
	}
	if roundTrip == nil {
		t.Fatal("readPoolTuning returned nil")
	}
	if roundTrip.PM != "dynamic" || roundTrip.MaxChildren != 12 {
		t.Errorf("roundTrip PM/MaxChildren = (%q, %d), want (dynamic, 12)", roundTrip.PM, roundTrip.MaxChildren)
	}
	wantIni := []PoolIni{
		{Key: "memory_limit", Value: "256M"},
		{Key: "max_execution_time", Value: "60"},
	}
	if !slices.Equal(roundTrip.Ini, wantIni) {
		t.Errorf("roundTrip.Ini = %+v, want %+v", roundTrip.Ini, wantIni)
	}

	// Default (nil tuning) pool returns nil from readPoolTuning when not legacy.
	defBody, _, err := sv.Pool(nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(poolFile, []byte(defBody), 0o644); err != nil {
		t.Fatal(err)
	}
	if gotNil, err := readPoolTuning(poolFile, sv.Entry.Domain, false); err != nil || gotNil != nil {
		t.Errorf("readPoolTuning on default pool = (%+v, %v), want (nil, nil)", gotNil, err)
	}
}
