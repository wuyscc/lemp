package helper

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"meow/internal/core/stack/site"
)

// stagedCalls are the nginx -t -c <tmp> runs (Stage) among the fake's calls.
func stagedCalls(f *siteFix) (staged int, rest []call) {
	for _, c := range f.fx.calls {
		if len(c) == 4 && c[0] == "nginx" && c[1] == "-t" && c[2] == "-c" {
			staged++
			continue
		}
		rest = append(rest, c)
	}
	return
}

// failStage makes the staged test (and only it) fail with text.
func failStage(f *siteFix, text string) {
	f.fx.on = func(c call) ([]byte, error, bool) {
		if len(c) == 4 && c[1] == "-t" && c[2] == "-c" {
			return []byte(text + " " + filepath.Dir(c[3])), errors.New("exit status 1"), true
		}
		return nil, nil, false
	}
}

func read(t *testing.T, f *siteFix, name string) Response {
	t.Helper()
	return do(f.s, ActionNginxFileRead, NginxFileArgs{Name: name})
}

func TestNginxFileNameAllowlist(t *testing.T) {
	f := newSiteFix(t)
	os.MkdirAll(filepath.Join(f.nginx, "snippets"), 0o755)
	os.WriteFile(filepath.Join(f.nginx, "a.conf"), []byte("server {}\n"), 0o644)
	os.WriteFile(filepath.Join(f.nginx, "snippets", "s.conf"), []byte("# s\n"), 0o644)
	os.WriteFile(filepath.Join(f.nginx, "00-lemp.conf"), []byte("# tuning\n"), 0o644)
	os.WriteFile(filepath.Join(f.base, "nginx", "nginx.conf"), []byte("events {}\n"), 0o644)

	for _, n := range []string{"a.conf", "snippets/s.conf"} {
		wantCode(t, read(t, f, n), "")
	}
	bad := []string{
		"", "../nginx.conf", "../conf.d/a.conf", "snippets/../a.conf", "./a.conf", "/etc/nginx/conf.d/a.conf",
		"00-lemp.conf", "a.conf/", "a.txt", "a", ".hidden.conf", "snippets/.x.conf", "snippets/sub/x.conf", "other/x.conf",
		"a\x00.conf", "a b.conf", "a.conf\n", "snippets/", "snippets", "..", "../../etc/passwd", `a\b.conf`,
		strings.Repeat("a", 250) + ".conf",
	}
	for _, n := range bad {
		if r := read(t, f, n); r.Error == nil || r.Error.Code != CodeInvalidArgs {
			t.Errorf("%q accepted for read: %+v", n, r)
		}
		wantCode(t, do(f.s, ActionNginxFileSave, NginxFileSaveArgs{Name: n, Content: "x"}), CodeInvalidArgs)
		wantCode(t, do(f.s, ActionNginxFileTest, NginxFileSaveArgs{Name: n, Content: "x"}), CodeInvalidArgs)
	}
	if len(f.fx.calls) != 0 {
		t.Fatalf("rejected names ran %v", f.fx.calls)
	}
	wantCode(t, read(t, f, "missing.conf"), CodeNotFound)
	wantCode(t, read(t, f, "snippets/missing.conf"), CodeNotFound)
	// Unknown fields are refused like everywhere else.
	wantCode(t, f.s.Handle(t.Context(), Request{Action: ActionNginxFileRead, Args: json.RawMessage(`{"name":"a.conf","x":1}`)}), CodeInvalidArgs)
}

func TestNginxFileSymlinks(t *testing.T) {
	f := newSiteFix(t)
	secret := filepath.Join(f.outside, "secret.conf")
	os.WriteFile(secret, []byte("top secret\n"), 0o644)
	os.Symlink(secret, filepath.Join(f.nginx, "evil.conf"))
	os.Symlink("a.conf", filepath.Join(f.nginx, "alias.conf"))
	os.WriteFile(filepath.Join(f.nginx, "a.conf"), []byte("server {}\n"), 0o644)
	os.Symlink(f.outside, filepath.Join(f.nginx, "snippets"))

	for _, n := range []string{"evil.conf", "alias.conf", "snippets/secret.conf"} {
		wantCode(t, read(t, f, n), CodePathEscape)
		wantCode(t, do(f.s, ActionNginxFileSave, NginxFileSaveArgs{Name: n, Content: "pwned\n"}), CodePathEscape)
	}
	// A new snippet must not be created through a snippets symlink either.
	wantCode(t, do(f.s, ActionNginxFileSave, NginxFileSaveArgs{Name: "snippets/new.conf", Content: "pwned\n"}), CodePathEscape)
	if b, _ := os.ReadFile(secret); string(b) != "top secret\n" {
		t.Fatalf("target of symlink changed: %q", b)
	}
	if _, err := os.Stat(filepath.Join(f.outside, "new.conf")); err == nil {
		t.Fatal("file created outside conf.d")
	}
	// Symlinks are not listed.
	r := do(f.s, ActionNginxFileList, struct{}{})
	wantCode(t, r, "")
	var l NginxFileListResult
	json.Unmarshal(r.Data, &l)
	if !reflect.DeepEqual(l.Files, []NginxFile{{Name: "a.conf", Size: 10}}) {
		t.Fatalf("%+v", l.Files)
	}
}

func TestNginxFileOversize(t *testing.T) {
	f := newSiteFix(t)
	big := strings.Repeat("a", MaxContentBytes+1)
	wantCode(t, do(f.s, ActionNginxFileSave, NginxFileSaveArgs{Name: "big.conf", Content: big}), CodeTooLarge)
	wantCode(t, do(f.s, ActionNginxFileTest, NginxFileSaveArgs{Name: "big.conf", Content: big}), CodeTooLarge)
	os.WriteFile(filepath.Join(f.nginx, "huge.conf"), []byte(big), 0o644)
	wantCode(t, read(t, f, "huge.conf"), CodeTooLarge)
	// Exactly the cap is fine.
	wantCode(t, do(f.s, ActionNginxFileSave, NginxFileSaveArgs{Name: "edge.conf", Content: big[:MaxContentBytes]}), "")
	for _, c := range []string{"bad\x00nul"} {
		wantCode(t, do(f.s, ActionNginxFileSave, NginxFileSaveArgs{Name: "x.conf", Content: c}), CodeInvalidArgs)
	}
	if _, err := os.Stat(filepath.Join(f.nginx, "x.conf")); err == nil {
		t.Fatal("rejected content written")
	}
}

func TestNginxFileListReadSave(t *testing.T) {
	f := newSiteFix(t)
	os.WriteFile(filepath.Join(f.nginx, "managed.com.conf"), []byte(managedConf), 0o644)
	os.WriteFile(filepath.Join(f.nginx, "inst.com.conf"), []byte(meowConf), 0o644)
	os.WriteFile(filepath.Join(f.nginx, "foreign.conf"), []byte("server {}\n"), 0o644)
	os.WriteFile(filepath.Join(f.nginx, "00-lemp.conf"), []byte("# t\n"), 0o644)
	os.WriteFile(filepath.Join(f.nginx, "panel.conf"), []byte("# meow-lemp: type=panel php=-\nserver {}\n"), 0o644)
	os.WriteFile(filepath.Join(f.nginx, "note.txt"), []byte("x"), 0o644)
	os.Mkdir(filepath.Join(f.nginx, "dir.conf"), 0o755)

	r := do(f.s, ActionNginxFileList, struct{}{})
	wantCode(t, r, "")
	var l NginxFileListResult
	json.Unmarshal(r.Data, &l)
	got := map[string]string{}
	for _, x := range l.Files {
		got[x.Name] = x.State
	}
	want := map[string]string{"managed.com.conf": "managed", "inst.com.conf": "installer", "foreign.conf": ""}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%v", got)
	}
	wantCode(t, read(t, f, "panel.conf"), CodeConflict)
	wantCode(t, do(f.s, ActionNginxFileSave, NginxFileSaveArgs{Name: "panel.conf", Content: "x"}), CodeConflict)
	wantCode(t, do(f.s, ActionNginxFileSave, NginxFileSaveArgs{Name: "new.conf", Content: "# meow-lemp: type=panel php=-\n"}), CodeConflict)

	// Save a brand-new snippet (the directory is created): stage, test, reload.
	f.fx.calls = nil
	wantCode(t, do(f.s, ActionNginxFileSave, NginxFileSaveArgs{Name: "snippets/x.conf", Content: "add_header X 1;\n"}), "")
	assertFile(t, filepath.Join(f.nginx, "snippets", "x.conf"), "add_header X 1;\n", 0o644)
	if n, rest := stagedCalls(f); n != 1 || !reflect.DeepEqual(rest, nginxOK) {
		t.Fatalf("staged %d, calls %v", n, f.fx.calls)
	}
	rr := read(t, f, "snippets/x.conf")
	wantCode(t, rr, "")
	var rd NginxFileReadResult
	json.Unmarshal(rr.Data, &rd)
	if rd.Content != "add_header X 1;\n" || rd.State != "" {
		t.Fatalf("%+v", rd)
	}
}

func TestNginxFileTestWritesNothing(t *testing.T) {
	f := newSiteFix(t)
	conf := filepath.Join(f.nginx, "a.conf")
	os.WriteFile(conf, []byte("server {}\n"), 0o644)
	r := do(f.s, ActionNginxFileTest, NginxFileSaveArgs{Name: "a.conf", Content: "server { listen 81; }\n"})
	wantCode(t, r, "")
	assertFile(t, conf, "server {}\n", 0o644)
	if n, rest := stagedCalls(f); n != 1 || len(rest) != 0 {
		t.Fatalf("test must only stage: %v", f.fx.calls)
	}

	f.fx.calls = nil
	failStage(f, "nginx: [emerg] unexpected end of file")
	r = do(f.s, ActionNginxFileTest, NginxFileSaveArgs{Name: "a.conf", Content: "server {\n"})
	wantCode(t, r, CodeNginxTestFailed)
	if !strings.Contains(r.Error.Message, "unexpected end of file") {
		t.Fatalf("nginx's message lost: %q", r.Error.Message)
	}
	assertFile(t, conf, "server {}\n", 0o644)
}

func TestNginxFileSaveStageFailureTouchesNothing(t *testing.T) {
	f := newSiteFix(t)
	conf := filepath.Join(f.nginx, "a.conf")
	os.WriteFile(conf, []byte("server {}\n"), 0o644)
	failStage(f, "nginx: [emerg] bad")
	wantCode(t, do(f.s, ActionNginxFileSave, NginxFileSaveArgs{Name: "a.conf", Content: "broken\n"}), CodeNginxTestFailed)
	assertFile(t, conf, "server {}\n", 0o644)
	if n, rest := stagedCalls(f); n != 1 || len(rest) != 0 {
		t.Fatalf("live nginx was run after a failed stage: %v", f.fx.calls)
	}
}

func TestNginxFileSaveRollsBack(t *testing.T) {
	f := newSiteFix(t)
	conf := filepath.Join(f.nginx, "a.conf")
	os.WriteFile(conf, []byte("server {}\n"), 0o644)

	// The live test fails (the stage passed): the old file is restored, no reload.
	f.fx.fail["nginx -t"] = errors.New("exit status 1")
	f.fx.out["nginx -t"] = []byte("nginx: [emerg] live says no")
	r := do(f.s, ActionNginxFileSave, NginxFileSaveArgs{Name: "a.conf", Content: "server { listen 81; }\n"})
	wantCode(t, r, CodeNginxTestFailed)
	assertFile(t, conf, "server {}\n", 0o644)
	for _, c := range f.fx.calls {
		if c[0] == "systemctl" {
			t.Fatalf("reloaded after a failed test: %v", f.fx.calls)
		}
	}

	// The reload fails: restored, and nginx is reloaded again with the old file.
	delete(f.fx.fail, "nginx -t")
	f.fx.calls = nil
	reloads := 0
	f.fx.on = func(c call) ([]byte, error, bool) {
		if len(c) > 1 && c[0] == "systemctl" && c[1] == "reload" {
			reloads++
			if reloads == 1 {
				return nil, errors.New("exit status 1"), true
			}
		}
		return nil, nil, false
	}
	wantCode(t, do(f.s, ActionNginxFileSave, NginxFileSaveArgs{Name: "a.conf", Content: "server { listen 81; }\n"}), CodeExecFailed)
	assertFile(t, conf, "server {}\n", 0o644)
	if reloads != 2 {
		t.Fatalf("want a second reload after the rollback, got %d: %v", reloads, f.fx.calls)
	}

	// A new file is removed again.
	f.fx.fail["nginx -t"] = errors.New("exit status 1")
	f.fx.on = nil
	wantCode(t, do(f.s, ActionNginxFileSave, NginxFileSaveArgs{Name: "new.conf", Content: "x\n"}), CodeNginxTestFailed)
	if _, err := os.Stat(filepath.Join(f.nginx, "new.conf")); err == nil {
		t.Fatal("new file left behind")
	}
}

func TestNginxFileUserEditedSurvivesSiteSave(t *testing.T) {
	f := newSiteFix(t)
	conf := filepath.Join(f.nginx, "example.com.conf")
	os.WriteFile(conf, []byte(managedConf), 0o644)

	// The user edits a panel-rendered vhost: the file is theirs now.
	edited := strings.Replace(managedConf, "server {}", "server { listen 80; server_name example.com; # mine\n}", 1)
	wantCode(t, do(f.s, ActionNginxFileSave, NginxFileSaveArgs{Name: "example.com.conf", Content: edited}), "")
	b, _ := os.ReadFile(conf)
	if !strings.Contains(string(b), site.ManagedMark+"; user-edited\n") || !strings.Contains(string(b), "# mine") || strings.Count(string(b), "managed-by") != 1 {
		t.Fatalf("mark missing:\n%s", b)
	}
	rd := read(t, f, "example.com.conf")
	var got NginxFileReadResult
	json.Unmarshal(rd.Data, &got)
	if got.State != "user-edited" {
		t.Fatalf("state %q", got.State)
	}
	// Saving it again keeps the mark (also when the editor sends the old line back).
	wantCode(t, do(f.s, ActionNginxFileSave, NginxFileSaveArgs{Name: "example.com.conf", Content: edited}), "")
	assertFileContains(t, conf, site.ManagedMark+"; user-edited\n")

	// A site save does not re-render it.
	before, _ := os.ReadFile(conf)
	f.fx.calls = nil
	wantCode(t, do(f.s, ActionNginxWriteVhost, VhostArgs{Domain: "example.com", PHP: "8.3", Root: "public"}), CodeConflict)
	wantCode(t, do(f.s, ActionNginxWriteVhost, VhostArgs{Domain: "example.com", PHP: "8.3", Root: "public", Adopt: true}), CodeConflict)
	if after, _ := os.ReadFile(conf); string(after) != string(before) || len(f.fx.calls) != 0 {
		t.Fatalf("user-edited vhost touched: %v", f.fx.calls)
	}

	// An explicit reset re-renders it with the plain managed mark.
	wantCode(t, do(f.s, ActionNginxWriteVhost, VhostArgs{Domain: "example.com", PHP: "8.3", Root: "public", ResetEdited: true}), "")
	b, _ = os.ReadFile(conf)
	if strings.Contains(string(b), "user-edited") || !strings.Contains(string(b), site.ManagedMark) {
		t.Fatalf("reset kept the mark:\n%s", b)
	}

	// Dropping the header of a managed site would orphan it: refused.
	wantCode(t, do(f.s, ActionNginxFileSave, NginxFileSaveArgs{Name: "example.com.conf", Content: "server {}\n"}), CodeInvalidArgs)

	// Deleting a site removes a hand-edited vhost too.
	wantCode(t, do(f.s, ActionNginxFileSave, NginxFileSaveArgs{Name: "example.com.conf", Content: edited}), "")
	wantCode(t, do(f.s, ActionNginxDeleteVhost, DomainArgs{"example.com"}), "")
	if _, err := os.Stat(conf); err == nil {
		t.Fatal("not deleted")
	}
}

func TestNginxFileInstallerAndForeignKeepState(t *testing.T) {
	f := newSiteFix(t)
	inst := filepath.Join(f.nginx, "inst.com.conf")
	os.WriteFile(inst, []byte(meowConf), 0o644)
	wantCode(t, do(f.s, ActionNginxFileSave, NginxFileSaveArgs{Name: "inst.com.conf", Content: meowConf + "# more\n"}), "")
	assertFile(t, inst, meowConf+"# more\n", 0o644) // still the installer's: adopt keeps working
	wantCode(t, do(f.s, ActionNginxWriteVhost, VhostArgs{Domain: "inst.com", PHP: "8.3", Root: "public", Adopt: true}), "")
}

func assertFileContains(t *testing.T, p, sub string) {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil || !strings.Contains(string(b), sub) {
		t.Fatalf("%s: %v\n%s\nwant %q", p, err, b, sub)
	}
}

func TestFixLabelsOnlyOnSELinuxFamilies(t *testing.T) {
	f := newSiteFix(t)
	wantCode(t, do(f.s, ActionNginxWriteVhost, VhostArgs{Domain: "example.com"}), "")
	for _, c := range f.fx.calls {
		if c[0] == "restorecon" {
			t.Fatal("restorecon on a non-SELinux config")
		}
	}
}
