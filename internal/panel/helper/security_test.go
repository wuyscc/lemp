package helper

import (
	"encoding/json"
	"fmt"
	"meow/internal/panel/helper/rpc"
	"os/exec"
	"strings"
	"testing"
)

const f2bStatus = "Status\n|- Number of jail:\t3\n`- Jail list:\tsshd, nginx-http-auth, bad;rm\n"

func f2bJail(banned string) string {
	return "Status for the jail: sshd\n|- Filter\n|  |- Currently failed:\t2\n|  |- Total failed:\t40\n|  `- File list:\t/var/log/auth.log\n" +
		"`- Actions\n   |- Currently banned:\t3\n   |- Total banned:\t9\n   `- Banned IP list:\t" + banned + "\n"
}

func TestFail2banParsesJails(t *testing.T) {
	s, fx := newTestServer(t)
	fx.out["fail2ban-client status"] = []byte(f2bStatus)
	fx.out["fail2ban-client status sshd"] = []byte(f2bJail("1.2.3.4 2001:db8::1 not-an-ip"))
	fx.out["fail2ban-client status nginx-http-auth"] = []byte(f2bJail(""))
	r := do(s, rpc.ActionSecurityFail2ban, struct{}{})
	wantCode(t, r, "")
	var res rpc.Fail2banResult
	json.Unmarshal(r.Data, &res)
	if !res.Installed || !res.Running || len(res.Jails) != 2 {
		t.Fatalf("%+v", res)
	}
	j := res.Jails[0]
	if j.Name != "sshd" || j.CurrentlyBanned != 3 || j.TotalBanned != 9 || j.CurrentlyFailed != 2 || j.TotalFailed != 40 ||
		strings.Join(j.BannedIPs, ",") != "1.2.3.4,2001:db8::1" {
		t.Errorf("%+v", j)
	}
	for _, c := range fx.calls { // the invalid jail name never reached argv
		if strings.Contains(strings.Join(c, " "), ";") {
			t.Errorf("unvalidated jail in argv: %v", c)
		}
	}
}

func TestFail2banCapsIPs(t *testing.T) {
	s, fx := newTestServer(t)
	fx.out["fail2ban-client status"] = []byte("`- Jail list:\tsshd\n")
	var ips []string
	for i := 0; i < rpc.MaxBannedIPs+50; i++ {
		ips = append(ips, fmt.Sprintf("10.0.%d.%d", i/200, i%200+1))
	}
	fx.out["fail2ban-client status sshd"] = []byte(f2bJail(strings.Join(ips, " ")))
	var res rpc.Fail2banResult
	json.Unmarshal(do(s, rpc.ActionSecurityFail2ban, struct{}{}).Data, &res)
	if j := res.Jails[0]; len(j.BannedIPs) != rpc.MaxBannedIPs || !j.IPsTruncated {
		t.Errorf("%d %v", len(j.BannedIPs), j.IPsTruncated)
	}
}

func TestFail2banStates(t *testing.T) {
	s, fx := newTestServer(t)
	fx.fail["fail2ban-client status"] = &exec.Error{Name: "fail2ban-client", Err: exec.ErrNotFound}
	var res rpc.Fail2banResult
	r := do(s, rpc.ActionSecurityFail2ban, struct{}{})
	wantCode(t, r, "")
	json.Unmarshal(r.Data, &res)
	if res.Installed || res.Running || res.Jails == nil {
		t.Errorf("not installed: %+v", res)
	}
	fx.fail["fail2ban-client status"] = fmt.Errorf("exit status 255")
	res = rpc.Fail2banResult{}
	json.Unmarshal(do(s, rpc.ActionSecurityFail2ban, struct{}{}).Data, &res)
	if !res.Installed || res.Running {
		t.Errorf("not running: %+v", res)
	}
}

func fw(t *testing.T, s *Server) map[string]rpc.FirewallBackend {
	t.Helper()
	r := do(s, rpc.ActionSecurityFirewall, struct{}{})
	wantCode(t, r, "")
	var res rpc.FirewallResult
	json.Unmarshal(r.Data, &res)
	m := map[string]rpc.FirewallBackend{}
	for _, b := range res.Backends {
		m[b.Name] = b
	}
	return m
}

func TestFirewallNothingInstalled(t *testing.T) {
	s, fx := newTestServer(t)
	nf := &exec.Error{Name: "x", Err: exec.ErrNotFound}
	for _, k := range []string{"ufw status", "firewall-cmd --state", "nft list ruleset"} {
		fx.fail[k] = nf
	}
	m := fw(t, s)
	if len(m) != 3 || m["ufw"].Installed || m["firewalld"].Installed || m["nftables"].Installed || m["ufw"].Ports == nil {
		t.Errorf("%+v", m)
	}
}

func TestFirewallUFW(t *testing.T) {
	s, fx := newTestServer(t)
	fx.out["ufw status"] = []byte("Status: active\n\nTo                         Action      From\n--                         ------      ----\n22/tcp                     ALLOW       Anywhere\n80,443/tcp                 ALLOW IN    Anywhere\nNginx Full                 ALLOW       Anywhere\n22/tcp (v6)                ALLOW       Anywhere (v6)\n3306                       DENY        Anywhere\n")
	fx.fail["firewall-cmd --state"] = &exec.Error{Name: "x", Err: exec.ErrNotFound}
	fx.fail["nft list ruleset"] = &exec.Error{Name: "x", Err: exec.ErrNotFound}
	u := fw(t, s)["ufw"]
	if !u.Installed || !u.Active || strings.Join(u.Ports, "|") != "22/tcp|80,443/tcp|Nginx Full" {
		t.Errorf("%+v", u)
	}
	fx.out["ufw status"] = []byte("Status: inactive\n")
	if u = fw(t, s)["ufw"]; !u.Installed || u.Active {
		t.Errorf("inactive: %+v", u)
	}
}

func TestFirewalldAndNft(t *testing.T) {
	s, fx := newTestServer(t)
	fx.out["firewall-cmd --state"] = []byte("running\n")
	fx.out["firewall-cmd --list-all"] = []byte("public (active)\n  target: default\n  services: ssh http https\n  ports: 8080/tcp 9000/udp\n  masquerade: no\n")
	fx.out["nft list ruleset"] = []byte("table inet filter {\n\tchain input {\n\t\ttype filter hook input priority 0; policy drop;\n\t\ttcp dport 22 accept\n\t\tct state established accept\n\t}\n}\n")
	m := fw(t, s)
	f := m["firewalld"]
	if !f.Active || strings.Join(f.Services, ",") != "ssh,http,https" || strings.Join(f.Ports, ",") != "8080/tcp,9000/udp" {
		t.Errorf("%+v", f)
	}
	if n := m["nftables"]; !n.Active || n.Rules != 2 {
		t.Errorf("%+v", n)
	}
	fx.out["firewall-cmd --state"] = []byte("not running\n")
	fx.fail["firewall-cmd --state"] = fmt.Errorf("exit status 252")
	if f = fw(t, s)["firewalld"]; !f.Installed || f.Active {
		t.Errorf("not running: %+v", f)
	}
}
