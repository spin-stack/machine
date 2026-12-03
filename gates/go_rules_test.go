// SPDX-License-Identifier: Apache-2.0

package gates_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"
)

// goFiles parses every Go file in the repository, comments kept, and hands each to check.
func goFiles(t *testing.T, check func(path string, fset *token.FileSet, f *ast.File)) {
	t.Helper()
	n := 0
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch d.Name() {
			case "_output", ".git", ".claude", ".cache", "node_modules":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") {
			return nil
		}
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, path, nil, parser.ParseComments)
		if err != nil {
			return err
		}
		n++
		check(path, fset, f)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if n < 200 {
		t.Fatalf("read %d Go files: the check reads almost nothing", n)
	}
}

func TestEveryGoFileCarriesTheLicence(t *testing.T) {
	goFiles(t, func(path string, _ *token.FileSet, f *ast.File) {
		if len(f.Comments) == 0 || f.Comments[0].List[0].Text != "// SPDX-License-Identifier: Apache-2.0" {
			t.Errorf("%s: does not open with // SPDX-License-Identifier: Apache-2.0", path)
		}
	})
}

// A library returns its error; cmd/ decides what a failure means.
func TestNoLibraryPanicsOrExits(t *testing.T) {
	goFiles(t, func(path string, fset *token.FileSet, f *ast.File) {
		if f.Name.Name == "main" || strings.HasSuffix(path, "_test.go") {
			return
		}
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			switch fn := call.Fun.(type) {
			case *ast.Ident:
				if fn.Name == "panic" {
					t.Errorf("%s: panics; return the error", fset.Position(call.Pos()))
				}
			case *ast.SelectorExpr:
				if pkg, ok := fn.X.(*ast.Ident); ok && (pkg.Name == "os" && fn.Sel.Name == "Exit" ||
					pkg.Name == "log" && strings.HasPrefix(fn.Sel.Name, "Fatal")) {
					t.Errorf("%s: %s.%s outside package main; return the error", fset.Position(call.Pos()), pkg.Name, fn.Sel.Name)
				}
			}
			return true
		})
	})
}
