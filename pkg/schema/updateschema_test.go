package schema

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/njdaniel/conch/pkg/updateschema"
)

// exportedNames returns the exported top-level names the given files declare:
// types, constants, variables and plain functions.
func exportedNames(t *testing.T, files []string) []string {
	t.Helper()
	fset := token.NewFileSet()
	var names []string
	for _, name := range files {
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range f.Decls {
			switch d := decl.(type) {
			case *ast.FuncDecl:
				if d.Recv == nil && d.Name.IsExported() {
					names = append(names, d.Name.Name)
				}
			case *ast.GenDecl:
				for _, spec := range d.Specs {
					switch s := spec.(type) {
					case *ast.TypeSpec:
						if s.Name.IsExported() {
							names = append(names, s.Name.Name)
						}
					case *ast.ValueSpec:
						for _, n := range s.Names {
							if n.IsExported() {
								names = append(names, n.Name)
							}
						}
					}
				}
			}
		}
	}
	slices.Sort(names)
	return names
}

// Every exported name in pkg/updateschema is re-exported here under the same
// name (updateschema.go, issue #3032), so callers of pkg/schema see no
// change.
func TestUpdateSchemaReexports(t *testing.T) {
	moved, err := filepath.Glob(filepath.Join("..", "updateschema", "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	moved = slices.DeleteFunc(moved, func(name string) bool { return strings.HasSuffix(name, "_test.go") })
	if len(moved) == 0 {
		t.Fatal("no source files in ../updateschema")
	}
	if got, want := exportedNames(t, []string{"updateschema.go"}), exportedNames(t, moved); !reflect.DeepEqual(got, want) {
		t.Errorf("updateschema.go re-exports %v,\npkg/updateschema declares %v", got, want)
	}
	// The aliases are the same types, so values pass between the packages
	// unconverted and encode identically.
	if reflect.TypeFor[UpdateFeedV1]() != reflect.TypeFor[updateschema.UpdateFeedV1]() {
		t.Error("UpdateFeedV1 is not an alias of updateschema.UpdateFeedV1")
	}
}
