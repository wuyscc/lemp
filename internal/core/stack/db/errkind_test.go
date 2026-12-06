package db

import (
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"strings"
	"testing"
)

// Every error type (name ending in Error) and Err* variable declared in this
// package must be listed here with the kind KindOf gives it, so a new typed
// error cannot silently fall back to KindOther.
var knownErrors = map[string]struct {
	kind   ErrKind
	sample error
}{
	"InvalidError":    {KindInvalid, &InvalidError{"x"}},
	"OwnedWriteError": {KindOwnedWrite, &OwnedWriteError{errors.New("x")}},
	"ClientError":     {KindClient, &ClientError{Err: errors.New("x")}},
	"ErrNotManaged":   {KindNotManaged, ErrNotManaged},
	"ErrExists":       {KindExists, ErrExists},
	"ErrNotOnServer":  {KindNotOnServer, ErrNotOnServer},
}

func TestEveryDeclaredErrorHasAKind(t *testing.T) {
	ents, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	var declared []string
	for _, e := range ents {
		if !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), e.Name(), nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		{
			for _, d := range f.Decls {
				g, ok := d.(*ast.GenDecl)
				if !ok {
					continue
				}
				for _, sp := range g.Specs {
					switch s := sp.(type) {
					case *ast.TypeSpec:
						if s.Name.IsExported() && strings.HasSuffix(s.Name.Name, "Error") {
							declared = append(declared, s.Name.Name)
						}
					case *ast.ValueSpec:
						for _, n := range s.Names {
							if strings.HasPrefix(n.Name, "Err") && n.Name != "ErrKinds" {
								declared = append(declared, n.Name)
							}
						}
					}
				}
			}
		}
	}
	for _, n := range declared {
		k, ok := knownErrors[n]
		if !ok {
			t.Errorf("%s is a db error with no kind: add it to kindRules and knownErrors", n)
			continue
		}
		if got := KindOf(k.sample); got != k.kind {
			t.Errorf("%s: KindOf = %q, want %q", n, got, k.kind)
		}
	}
	if len(declared) != len(knownErrors) {
		t.Errorf("declared %v, known %d", declared, len(knownErrors))
	}
	if len(ErrKinds) != len(knownErrors)+1 || ErrKinds[len(ErrKinds)-1] != KindOther {
		t.Errorf("ErrKinds = %v", ErrKinds)
	}
}
