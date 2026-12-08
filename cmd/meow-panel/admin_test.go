package main

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"meow/internal/core/paneladmin"
)

func TestManageAdminHandoff(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	var out bytes.Buffer
	if err := manageAdmin(ctx, false, dir, "operator", strings.NewReader(""), &out); err != nil {
		t.Fatal(err)
	}
	var result paneladmin.SetupResult
	if err := json.Unmarshal(out.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if !result.Created || result.Username != "operator" || len(result.Password) < 12 {
		t.Fatal("generated password was not returned through the private handoff")
	}
	out.Reset()
	if err := manageAdmin(ctx, false, dir, "another", strings.NewReader("configured-password"), &out); err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(out.String()) != `{"created":false}` {
		t.Fatal("reinstall did not retain the existing account")
	}
	out.Reset()
	if err := manageAdmin(ctx, true, dir, "operator", strings.NewReader("a-new-password"), &out); err != nil {
		t.Fatal(err)
	}
	if out.Len() != 0 {
		t.Fatal("reset revealed credentials on stdout")
	}
}
