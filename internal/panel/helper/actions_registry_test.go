package helper

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strings"
	"testing"
)

// TestEveryActionConstantHasAHandler derives the action list
// from the Action* constants in rpc/protocol.go, so a constant without a
// handler fails here instead of answering "unknown action" at run time.
func TestEveryActionConstantHasAHandler(t *testing.T) {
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
	for name, wire := range consts {
		if s.actions[wire] == nil {
			t.Errorf("rpc.%s (%q) has no handler in Server.actions", name, wire)
		}
	}
}
