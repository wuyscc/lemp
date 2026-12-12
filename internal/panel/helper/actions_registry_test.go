package helper

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strings"
	"testing"
)

// TestEveryActionConstantIsDeclared derives the action list from the Action*
// constants in rpc/protocol.go: each has exactly one declaration with a
// handler (a map literal rejects a second one), so a constant without one
// fails here instead of answering "unknown action" at run time, and no
// declaration names an action the panel cannot send.
func TestEveryActionConstantIsDeclared(t *testing.T) {
	files, err := filepath.Glob("rpc/*.go")
	if err != nil || len(files) == 0 {
		t.Fatalf("no rpc sources: %v", err)
	}
	fset := token.NewFileSet()
	consts := map[string]string{} // constant name -> wire name
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		tree, err := parser.ParseFile(fset, f, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		isProtocol := filepath.Base(f) == "protocol.go"
		ast.Inspect(tree, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.ValueSpec:
				if !isProtocol {
					return true
				}
				for i, id := range n.Names {
					if !strings.HasPrefix(id.Name, "Action") || i >= len(n.Values) {
						continue
					}
					if lit, ok := n.Values[i].(*ast.BasicLit); ok && lit.Kind == token.STRING {
						consts[id.Name] = strings.Trim(lit.Value, `"`)
					}
				}
			}
			return true
		})
	}
	if len(consts) == 0 {
		t.Fatal("found no Action constants in rpc/protocol.go")
	}
	s, _ := newTestServer(t)
	wires := map[string]bool{}
	for name, wire := range consts {
		wires[wire] = true
		if s.actions[wire].run == nil {
			t.Errorf("rpc.%s (%q) has no declaration with a handler in Server.declare", name, wire)
		}
	}
	for wire := range s.actions {
		if !wires[wire] {
			t.Errorf("declaration for %q, which is no rpc.Action* constant", wire)
		}
	}
}
