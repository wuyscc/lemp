package site

import (
	"strings"
	"testing"
)

func TestUserEditedMark(t *testing.T) {
	body := "server {\n    server_name a.com;\n}\n"
	conf := Header("php", "8.3", "/var/www/a.com") + body
	if v := Parse(conf); !v.Managed || v.UserEdited {
		t.Fatalf("%+v", v)
	}
	ed := MarkUserEdited(conf)
	v := Parse(ed)
	if !v.Managed || !v.UserEdited || !v.Meow || v.Type != "php" || v.PHP != "8.3" || v.Base != "/var/www/a.com" {
		t.Fatalf("%+v\n%s", v, ed)
	}
	if strings.Count(ed, "managed-by") != 1 || !strings.HasSuffix(ed, body) {
		t.Fatalf("mark duplicated or body changed:\n%s", ed)
	}
	if MarkUserEdited(ed) != ed {
		t.Fatal("marking is not idempotent")
	}
	// No panel mark yet (an installer vhost): the line is added after the header.
	inst := "# meow-lemp: type=php php=8.3\n# root: /var/www/a.com\n" + body
	if v := Parse(MarkUserEdited(inst)); !v.UserEdited || v.Base != "/var/www/a.com" {
		t.Fatalf("%+v", v)
	}
	// Foreign files are not the panel's to mark.
	if got := MarkUserEdited(body); got != body {
		t.Fatal(got)
	}
	// The mark must be exact: a lookalike suffix is still plain managed.
	if v := Parse("# meow-lemp: type=php php=-\n# root: /b\n" + ManagedMark + "; user-edited-not\nserver {}\n"); v.UserEdited {
		t.Fatal("lookalike accepted")
	}
}
