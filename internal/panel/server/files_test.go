package server

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"meow/internal/panel/helper/rpc"
)

// newFileEnv creates a site through the API (so its directory exists) and
// returns its id.
func newFileEnv(t *testing.T) (*siteEnv, string) {
	t.Helper()
	se := newSiteEnv(t)
	code, out := se.req(t, "POST", "/api/v1/sites", site("example.com"))
	if code != 201 {
		t.Fatalf("create %d %v", code, out)
	}
	return se, fmt.Sprint(out["data"].(map[string]any)["id"])
}

func TestFilesRequireAuth(t *testing.T) {
	se, id := newFileEnv(t)
	for _, r := range [][2]string{{"GET", "/files"}, {"DELETE", "/files?path=a"}, {"GET", "/files/content?path=a"}, {"PUT", "/files/content"},
		{"POST", "/files/dir"}, {"POST", "/files/rename"}, {"POST", "/files/upload"}, {"GET", "/cron"}, {"POST", "/cron"}, {"PUT", "/cron/1"}, {"DELETE", "/cron/1"}} {
		if res, _ := do(t, se.app, r[0], "/api/v1/sites/"+id+r[1], "{}", "", true); res.StatusCode != 401 {
			t.Errorf("%v: %d", r, res.StatusCode)
		}
	}
}

func TestFilesFlow(t *testing.T) {
	se, id := newFileEnv(t)
	base := "/api/v1/sites/" + id + "/files"
	site := filepath.Join(filepath.Dir(se.www), "meow", "example.com", "public_html")

	code, out := se.req(t, "POST", base+"/dir", map[string]any{"path": "src"})
	if code != 201 {
		t.Fatalf("mkdir %d %v", code, out)
	}
	if code, out = se.req(t, "POST", base+"/dir", map[string]any{"path": "src"}); code != 409 {
		t.Fatalf("mkdir again %d %v", code, out)
	}
	code, out = se.req(t, "PUT", base+"/content", map[string]any{"path": "src/a.php", "content": "<?php echo 1;\n"})
	if code != 200 {
		t.Fatalf("write %d %v", code, out)
	}
	if want := []string{rpc.ActionFSWrite}; fmt.Sprint(se.h.calls) != fmt.Sprint(want) {
		t.Fatalf("calls %v", se.h.calls)
	}
	code, out = se.req(t, "GET", base+"/content?path=src/a.php", nil)
	d, _ := out["data"].(map[string]any)
	if code != 200 || d["content"] != "<?php echo 1;\n" || d["path"] != "src/a.php" || d["size"] != 14.0 {
		t.Fatalf("read %d %v", code, out)
	}
	code, out = se.req(t, "GET", base+"?path=src", nil)
	d, _ = out["data"].(map[string]any)
	es, _ := d["entries"].([]any)
	if code != 200 || len(es) != 1 || es[0].(map[string]any)["name"] != "a.php" || es[0].(map[string]any)["type"] != "file" || es[0].(map[string]any)["modified"] == "" {
		t.Fatalf("list %d %v", code, out)
	}
	// The site root lists with no path.
	if code, out = se.req(t, "GET", base, nil); code != 200 || len(out["data"].(map[string]any)["entries"].([]any)) < 2 {
		t.Fatalf("root list %d %v", code, out)
	}

	if code, out = se.req(t, "POST", base+"/rename", map[string]any{"from": "src/a.php", "to": "src/b.php"}); code != 200 {
		t.Fatalf("rename %d %v", code, out)
	}
	if _, err := os.Stat(filepath.Join(site, "src", "b.php")); err != nil {
		t.Fatal("not renamed")
	}
	if code, _ = se.req(t, "POST", base+"/rename", map[string]any{"from": "src/b.php", "to": "src"}); code != 409 {
		t.Fatalf("rename onto existing %d", code)
	}

	// Non-empty folder needs recursive.
	if code, out = se.req(t, "DELETE", base+"?path=src", nil); code != 409 || out["error"].(map[string]any)["code"] != "not_empty" {
		t.Fatalf("delete non-empty %d %v", code, out)
	}
	if code, _ = se.req(t, "DELETE", base+"?path=src&recursive=true", nil); code != 200 {
		t.Fatalf("delete recursive %d", code)
	}
	if _, err := os.Stat(filepath.Join(site, "src")); err == nil {
		t.Fatal("src left")
	}
	if code, _ = se.req(t, "DELETE", base+"?path=src", nil); code != 404 {
		t.Fatalf("delete missing %d", code)
	}
}

func TestFilesRejectBadInput(t *testing.T) {
	se, id := newFileEnv(t)
	base := "/api/v1/sites/" + id + "/files"
	for _, p := range []string{"../x", "/etc/passwd", "a/../b", "a//b", "a%00b", "a%5Cb"} {
		for _, r := range [][2]string{{"GET", base + "?path=" + p}, {"GET", base + "/content?path=" + p}, {"DELETE", base + "?path=" + p}} {
			if code, _ := se.req(t, r[0], r[1], nil); code != 422 {
				t.Errorf("%v: %d", r, code)
			}
		}
	}
	// The site root is not deletable or readable as a file.
	for _, r := range [][2]string{{"DELETE", base}, {"DELETE", base + "?path=&recursive=true"}, {"GET", base + "/content"}} {
		if code, _ := se.req(t, r[0], r[1], nil); code != 422 {
			t.Errorf("%v: %d", r, code)
		}
	}
	for _, b := range []map[string]any{{"path": "../x", "content": "a"}, {"path": "", "content": "a"}, {"path": "/abs"}} {
		if code, _ := se.req(t, "PUT", base+"/content", b); code != 422 {
			t.Errorf("write %v: %d", b, code)
		}
		if code, _ := se.req(t, "POST", base+"/dir", b); code != 422 {
			t.Errorf("mkdir %v: %d", b, code)
		}
	}
	if code, _ := se.req(t, "POST", base+"/rename", map[string]any{"from": "a", "to": "../b"}); code != 422 {
		t.Errorf("rename: %d", code)
	}
	if len(se.h.calls) != 0 {
		t.Fatalf("helper was called: %v", se.h.calls)
	}
	// Unknown site / bad id.
	for _, u := range []string{"/api/v1/sites/999/files", "/api/v1/sites/x/files"} {
		if code, _ := se.req(t, "GET", u, nil); code != 404 {
			t.Errorf("%s: %d", u, code)
		}
	}
	// Symlink escape reaches the helper and is refused there.
	os.Symlink(se.nginx, filepath.Join(filepath.Dir(se.www), "meow", "example.com", "public_html", "esc"))
	if code, out := se.req(t, "GET", base+"?path=esc", nil); code != 422 || out["error"].(map[string]any)["code"] != "path_escape" {
		t.Fatalf("escape %d %v", code, out)
	}
	if code, out := se.req(t, "PUT", base+"/content", map[string]any{"path": "esc/pwn", "content": "x"}); code != 422 {
		t.Fatalf("escape write %d %v", code, out)
	}
}

func TestFilesReadErrors(t *testing.T) {
	se, id := newFileEnv(t)
	site := filepath.Join(filepath.Dir(se.www), "meow", "example.com", "public_html")
	os.WriteFile(filepath.Join(site, "bin"), []byte("a\x00b"), 0o640)
	os.WriteFile(filepath.Join(site, "big"), bytes.Repeat([]byte("a"), rpc.MaxEditBytes+1), 0o640)
	base := "/api/v1/sites/" + id + "/files/content"
	if code, out := se.req(t, "GET", base+"?path=bin", nil); code != 415 || out["error"].(map[string]any)["code"] != "binary" {
		t.Fatalf("binary %d %v", code, out)
	}
	if code, out := se.req(t, "GET", base+"?path=big", nil); code != 413 {
		t.Fatalf("big %d %v", code, out)
	}
	if code, _ := se.req(t, "GET", base+"?path=nope", nil); code != 404 {
		t.Fatalf("missing %d", code)
	}
	if code, _ := se.req(t, "PUT", base, map[string]any{"path": "x", "content": strings.Repeat("a", rpc.MaxEditBytes+1)}); code != 413 {
		t.Fatalf("big write %d", code)
	}
}

func upload(t *testing.T, se *siteEnv, id string, fields map[string]string, name string, data []byte) (int, map[string]any) {
	t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	for k, v := range fields {
		mw.WriteField(k, v)
	}
	if name != "" {
		fw, _ := mw.CreateFormFile("file", name)
		fw.Write(data)
	}
	mw.Close()
	req := httptest.NewRequest("POST", "/api/v1/sites/"+id+"/files/upload", &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("X-Requested-With", "meow-panel")
	req.Header.Set("Cookie", "lemp_session="+se.tok)
	res, err := se.app.Test(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(res.Body)
	var out map[string]any
	json.Unmarshal(b, &out)
	return res.StatusCode, out
}

func TestFilesUpload(t *testing.T) {
	se, id := newFileEnv(t)
	site := filepath.Join(filepath.Dir(se.www), "meow", "example.com", "public_html")
	os.Mkdir(filepath.Join(site, "up"), 0o755)
	data := []byte("\x89PNG\x00\x01binary")

	code, out := upload(t, se, id, map[string]string{"path": "up"}, "pic.png", data)
	if code != 201 || out["data"].(map[string]any)["path"] != "up/pic.png" {
		t.Fatalf("upload %d %v", code, out)
	}
	if b, _ := os.ReadFile(filepath.Join(site, "up", "pic.png")); !bytes.Equal(b, data) {
		t.Fatalf("content %q", b)
	}
	if code, _ = upload(t, se, id, map[string]string{"path": "up"}, "pic.png", data); code != 409 {
		t.Fatalf("again %d", code)
	}
	if code, _ = upload(t, se, id, map[string]string{"path": "up", "overwrite": "true"}, "pic.png", []byte("v2")); code != 201 {
		t.Fatalf("overwrite %d", code)
	}
	if code, _ = upload(t, se, id, nil, "root.txt", []byte("r")); code != 201 {
		t.Fatalf("root upload %d", code)
	}
	if _, err := os.Stat(filepath.Join(site, "root.txt")); err != nil {
		t.Fatal("root upload missing")
	}
	if code, _ = upload(t, se, id, map[string]string{"path": "up"}, "big.bin", make([]byte, rpc.MaxUploadBytes+1)); code != 413 {
		t.Fatalf("big %d", code)
	}
	if code, _ = upload(t, se, id, map[string]string{"path": "up"}, "max.bin", make([]byte, rpc.MaxUploadBytes)); code != 201 {
		t.Fatalf("max %d", code)
	}
	for _, bad := range []struct{ path, name string }{{"../x", "a"}, {"/abs", "a"}, {"up", ".."}, {"up", ""}} {
		if code, _ = upload(t, se, id, map[string]string{"path": bad.path}, bad.name, []byte("x")); code != 422 {
			t.Errorf("%+v: %d", bad, code)
		}
	}
	// The multipart parser reduces a client-sent name to its last element.
	if code, out = upload(t, se, id, map[string]string{"path": "up"}, "../../evil", []byte("x")); code != 201 || out["data"].(map[string]any)["path"] != "up/evil" {
		t.Fatalf("traversal name %d %v", code, out)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(se.www), "evil")); err == nil {
		t.Fatal("escaped")
	}
}
