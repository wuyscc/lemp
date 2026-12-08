package cli

import (
	"bytes"
	"testing"

	"meow/internal/core/stack/site"
)

func TestPrintSites(t *testing.T) {
	plain := site.Entry{Domain: "b.example.com", Type: "static", Root: "/var/www/b.example.com"}
	var out bytes.Buffer
	if err := printSites(&out, []site.Entry{plain}); err != nil {
		t.Fatal(err)
	}
	// Unchanged on a host without isolated sites.
	want := "DOMAIN         TYPE    PHP  ROOT\n" +
		"b.example.com  static  -    /var/www/b.example.com\n"
	if out.String() != want {
		t.Errorf("list =\n%q\nwant\n%q", out.String(), want)
	}

	out.Reset()
	iso := site.Entry{Domain: "a.example.com", Type: "php", PHP: "8.3", Root: "/meow/a.example.com/public_html", User: "s_a_example_com"}
	if err := printSites(&out, []site.Entry{iso, plain}); err != nil {
		t.Fatal(err)
	}
	want = "DOMAIN         TYPE    PHP  USER             ROOT\n" +
		"a.example.com  php     8.3  s_a_example_com  /meow/a.example.com/public_html\n" +
		"b.example.com  static  -    -                /var/www/b.example.com\n"
	if out.String() != want {
		t.Errorf("list =\n%q\nwant\n%q", out.String(), want)
	}
}
