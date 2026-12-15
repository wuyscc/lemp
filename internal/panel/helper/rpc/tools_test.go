package rpc

import (
	"strings"
	"testing"
)

func TestValidJobID(t *testing.T) {
	good := []string{"0123456789abcdef", "ffffffffffffffff", "0000000000000000"}
	for _, id := range good {
		if !ValidJobID(id) {
			t.Errorf("ValidJobID(%q) = false, want true", id)
		}
	}
	bad := []string{
		"",
		"0123456789abcde",   // 15 chars
		"0123456789abcdef0", // 17 chars
		"0123456789ABCDEF",  // uppercase
		"0123456789abcdeg",  // non-hex
		"../0123456789abcd",
	}
	for _, id := range bad {
		if ValidJobID(id) {
			t.Errorf("ValidJobID(%q) = true, want false", id)
		}
	}
}

func TestLookupToolSpec(t *testing.T) {
	for _, id := range ToolIDs() {
		sp, ok := LookupToolSpec(id)
		if !ok || sp.ID != id {
			t.Errorf("LookupToolSpec(%q) = (%+v, %v)", id, sp, ok)
		}
	}
	if _, ok := LookupToolSpec("rm"); ok {
		t.Error("LookupToolSpec(\"rm\") = true, want false")
	}
}

func TestCheckToolRunArgs(t *testing.T) {
	good := []ToolRunArgs{
		{Tool: ToolWPInstall, Domain: "wp.example.com", PHP: "8.3", Admin: &WPAdmin{User: "admin", Email: "a@example.com", Password: "good-password", Title: "Blog"}},
		{Tool: ToolWPInstall, Domain: "wp.example.com"},
		{Tool: ToolLaravelNew, Domain: "app.example.com", PHP: "8.3", DB: true},
		{Tool: ToolPMAInstall, Domain: "pma.example.com"},
		{Tool: ToolPHPSet, PHP: "8.3", Settings: map[string]string{"memory_limit": "128M"}},
		{Tool: ToolStatus},
	}
	for _, a := range good {
		if err := CheckToolRunArgs(a); err != nil {
			t.Errorf("CheckToolRunArgs(%+v) = %+v, want nil", a, err)
		}
	}

	bad := []struct {
		args  ToolRunArgs
		field string
	}{
		{ToolRunArgs{Tool: "rm"}, "tool"},
		{ToolRunArgs{Tool: ToolWPInstall}, "domain"},
		{ToolRunArgs{Tool: ToolWPInstall, Domain: "Bad.com"}, "domain"},
		{ToolRunArgs{Tool: ToolPMAInstall}, "domain"},
		{ToolRunArgs{Tool: ToolPMAInstall, Domain: "Bad.com"}, "domain"},
		{ToolRunArgs{Tool: ToolPMAInstall, Domain: "pma.example.com", PHP: "8.3"}, "php"},
		{ToolRunArgs{Tool: "pma_attach", Domain: "a.example.com"}, "tool"},
		{ToolRunArgs{Tool: ToolWPInstall, Domain: "a.example.com", DB: true}, "db"},
		{ToolRunArgs{Tool: ToolLaravelNew, Domain: "a.example.com", DBName: "app_db"}, "db"},
		{ToolRunArgs{Tool: ToolPMAInstall, Domain: "pma.example.com", DBName: "pma_db"}, "db"},
		{ToolRunArgs{Tool: ToolPMAInstall, Domain: "pma.example.com", User: "pmauser"}, "user"},
		{ToolRunArgs{Tool: ToolStatus, CreationKey: "abc123"}, "creation_key"},
		{ToolRunArgs{Tool: ToolStatus, Admin: &WPAdmin{User: "admin"}}, "admin"},
		{ToolRunArgs{Tool: ToolWPInstall, Domain: "a.example.com", Settings: map[string]string{"memory_limit": "128M"}}, "settings"},
		{ToolRunArgs{Tool: ToolPHPSet}, "settings"},
		{ToolRunArgs{Tool: ToolPHPSet, Settings: map[string]string{}}, "settings"},
		{ToolRunArgs{Tool: ToolPHPSet, Settings: map[string]string{"memory_limit": "128"}}, "settings.memory_limit"},
		{ToolRunArgs{Tool: ToolWPInstall, Domain: "a.example.com", Admin: &WPAdmin{User: "a b"}}, "admin.user"},
		{ToolRunArgs{Tool: ToolWPInstall, Domain: "a.example.com", Admin: &WPAdmin{User: "admin", Email: "nope"}}, "admin.email"},
		{ToolRunArgs{Tool: ToolWPInstall, Domain: "a.example.com", Admin: &WPAdmin{User: "admin", Password: "short"}}, "admin.password"},
		{ToolRunArgs{Tool: ToolWPInstall, Domain: "a.example.com", Admin: &WPAdmin{User: "admin", Password: strings.Repeat("a", 129)}}, "admin.password"},
		{ToolRunArgs{Tool: ToolWPInstall, Domain: "a.example.com", Admin: &WPAdmin{User: "admin", Password: "bad\npass"}}, "admin.password"},
		{ToolRunArgs{Tool: ToolWPInstall, Domain: "a.example.com", Admin: &WPAdmin{User: "admin", Title: "x\ny"}}, "admin.title"},
		{ToolRunArgs{Tool: ToolWPInstall, Domain: "a.example.com", Admin: &WPAdmin{User: "admin", Title: strings.Repeat("a", 101)}}, "admin.title"},
	}
	for _, tc := range bad {
		err := CheckToolRunArgs(tc.args)
		if err == nil {
			t.Errorf("CheckToolRunArgs(%+v) = nil, want field %q", tc.args, tc.field)
			continue
		}
		if err.Code != CodeInvalidArgs || err.Field != tc.field {
			t.Errorf("CheckToolRunArgs(%+v) = %+v, want code=%s field=%q", tc.args, err, CodeInvalidArgs, tc.field)
		}
	}
}
