package provider

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

var streamOriginSites = map[string]bool{"tbcpl.go": true, "vidrock.go": true}

func streamOriginAssignments(t *testing.T) map[string][]string {
	t.Helper()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	found := map[string][]string{}
	fset := token.NewFileSet()
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(f, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.CompositeLit:
				sel, ok := x.Type.(*ast.SelectorExpr)
				if !ok || sel.Sel.Name != "Stream" {
					return true
				}
				for _, el := range x.Elts {
					if kv, ok := el.(*ast.KeyValueExpr); ok {
						if id, ok := kv.Key.(*ast.Ident); ok && id.Name == "Origin" {
							found[name] = append(found[name], fset.Position(kv.Pos()).String())
						}
					}
				}
			case *ast.AssignStmt:
				for _, lhs := range x.Lhs {
					if sel, ok := lhs.(*ast.SelectorExpr); ok && sel.Sel.Name == "Origin" {
						found[name] = append(found[name], fset.Position(sel.Pos()).String())
					}
				}
			}
			return true
		})
	}
	return found
}

func TestOnlyVidrockAndTBCPLPeakSetAStreamOrigin(t *testing.T) {
	found := streamOriginAssignments(t)
	var stray []string
	for file, sites := range found {
		if !streamOriginSites[file] {
			stray = append(stray, sites...)
		}
	}
	sort.Strings(stray)
	if len(stray) > 0 {
		t.Fatalf("media.Stream.Origin is set at %v; every other provider must leave it empty so no Origin header is sent", stray)
	}
	if len(found["vidrock.go"]) == 0 {
		t.Fatal("vidrock.go no longer sets a stream Origin, so players and downloads stop sending the one its probes send")
	}
}
