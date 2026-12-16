package server

import (
	"errors"
	"testing"

	"meow/internal/panel/helper/rpc"
)

func remoteOf(t *testing.T, out map[string]any) map[string]any {
	t.Helper()
	d, _ := out["data"].(map[string]any)
	r, ok := d["remote_access"].(map[string]any)
	if !ok {
		t.Fatalf("no remote_access: %v", out)
	}
	return r
}

func TestDBServerInfoReportsRemoteAccess(t *testing.T) {
	de := newDBEnv(t)
	de.h.on = func(action string, _ any) (any, bool) {
		if action != rpc.ActionDBNetworkGet {
			return nil, false
		}
		return rpc.DBNetworkInfo{Engine: "mariadb", File: "/etc/mysql/mariadb.conf.d/99-lemp-network.cnf", Setting: "unset",
			Live:     &rpc.DBNetworkLive{BindAddress: "*", Port: 3306, Public: true},
			Firewall: &rpc.DBFirewallHint{Active: true, Backend: "nftables"}}, true
	}
	code, out := de.req(t, "GET", "/api/v1/db-server", nil)
	r := remoteOf(t, out)
	if code != 200 || r["enabled"] != false || r["listening_public"] != true || r["bind_address"] != "*" ||
		r["port"] != float64(3306) || r["setting"] != "unset" || r["server_reachable"] != true {
		t.Fatalf("%d %v", code, r)
	}
	if fw := r["firewall"].(map[string]any); fw["active"] != true || fw["port_rule"] != false {
		t.Fatalf("firewall %v", fw)
	}
}

func TestDBServerInfoWithoutTheHelperStillAnswers(t *testing.T) {
	de := newDBEnv(t)
	de.h.fail[rpc.ActionDBNetworkGet] = errors.New("helper down")
	code, out := de.req(t, "GET", "/api/v1/db-server", nil)
	d := out["data"].(map[string]any)
	if code != 200 || d["engine"] != "mariadb" || d["remote_access"] != nil {
		t.Fatalf("%d %v", code, out)
	}
}

func TestSetRemoteAccess(t *testing.T) {
	de := newDBEnv(t)
	var sent *bool
	de.h.on = func(action string, args any) (any, bool) {
		if action != rpc.ActionDBNetworkSet {
			return nil, false
		}
		sent = args.(rpc.DBNetworkArgs).Remote
		return rpc.DBNetworkInfo{Setting: "remote", Live: &rpc.DBNetworkLive{BindAddress: "0.0.0.0", Port: 3306, Public: true}}, true
	}
	code, out := de.req(t, "PUT", "/api/v1/db-server/remote-access", map[string]any{"enabled": true})
	d := out["data"].(map[string]any)
	if code != 200 || sent == nil || !*sent || d["enabled"] != true || d["bind_address"] != "0.0.0.0" {
		t.Fatalf("%d %v sent=%v", code, out, sent)
	}
	var action, detail string
	if err := de.db.QueryRow(`SELECT action, detail FROM audit_log ORDER BY id DESC LIMIT 1`).Scan(&action, &detail); err != nil {
		t.Fatal(err)
	}
	if action != "db-server.remote-access.update" || detail != "remote access on" {
		t.Fatalf("audit %q %q", action, detail)
	}
	if code, _ := de.req(t, "PUT", "/api/v1/db-server/remote-access", map[string]any{"enabled": false}); code != 200 || *sent {
		t.Fatalf("off: %d sent=%v", code, *sent)
	}
	if err := de.db.QueryRow(`SELECT detail FROM audit_log ORDER BY id DESC LIMIT 1`).Scan(&detail); err != nil || detail != "remote access off" {
		t.Fatalf("audit %q %v", detail, err)
	}
}

func TestSetRemoteAccessValidatesAndMapsErrors(t *testing.T) {
	de := newDBEnv(t)
	if code, _ := de.req(t, "PUT", "/api/v1/db-server/remote-access", map[string]any{}); code != 422 {
		t.Fatalf("missing enabled: %d", code)
	}
	if code, _ := de.req(t, "PUT", "/api/v1/db-server/remote-access", map[string]any{"enabled": "yes"}); code != 422 && code != 400 {
		t.Fatalf("bad type: %d", code)
	}
	if len(de.h.calls) != 0 {
		t.Fatalf("helper called: %v", de.h.calls)
	}
	for _, c := range []struct {
		code   string
		status int
	}{{rpc.CodeDBNetworkNotTaken, 502}, {rpc.CodeDBNetworkEdited, 409}, {rpc.CodeBusy, 409}} {
		de.h.fail[rpc.ActionDBNetworkSet] = &rpc.Error{Code: c.code, Message: "/etc/secret path detail"}
		status, out := de.req(t, "PUT", "/api/v1/db-server/remote-access", map[string]any{"enabled": true})
		code, msg, _ := errOf(out)
		if status != c.status || (c.code != rpc.CodeBusy && code != c.code) {
			t.Fatalf("%s: %d %v", c.code, status, out)
		}
		if c.code != rpc.CodeBusy && msg == "/etc/secret path detail" {
			t.Fatalf("%s: helper message leaked", c.code)
		}
	}
}

func TestSetRemoteAccessWithoutADatabaseServer(t *testing.T) {
	se := newSiteEnv(t)
	se.env.DB.Engine = ""
	code, out := se.req(t, "PUT", "/api/v1/db-server/remote-access", map[string]any{"enabled": false})
	if c, _, _ := errOf(out); code != 409 || c != "db_not_installed" {
		t.Fatalf("%d %v", code, out)
	}
	for _, c := range se.h.calls {
		if c == rpc.ActionDBNetworkSet {
			t.Fatal("helper called without an engine")
		}
	}
}

func TestOnlyAdminsChangeRemoteAccess(t *testing.T) {
	app := roleApp(t)
	for role, forbidden := range map[string]bool{"admin": false, "operator": true, "viewer": true} {
		res, _ := do(t, app, "PUT", "/api/v1/db-server/remote-access", `{"enabled":false}`, roleLogin(t, app, role), true)
		if (res.StatusCode == 403) != forbidden {
			t.Fatalf("%s: PUT remote-access = %d, forbidden want %v", role, res.StatusCode, forbidden)
		}
	}
}
