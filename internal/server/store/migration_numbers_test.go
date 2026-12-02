package store

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// This is the cheap guard against migration-number collisions (RelEng P0.7,
// #2345): on 2026-12-01 three PRs all wanted slot 60. Named migrations and
// migrations.lock (P1.4, #2370; migration_lock.go) now make the collision a git
// conflict on one lock line, and migration_lock_test.go checks names, order and
// the lock. These tests stay for the named *Migration constants other code
// uses: they find them by parsing the package source (no hand-kept list) and
// fail with a message naming both sources.

type migrationConst struct {
	name  string
	value int
	where string // file:line
}

// namedMigrationConstants returns every integer constant whose name ends in
// "Migration", declared in a non-test file of this package.
func namedMigrationConstants(t *testing.T) []migrationConst {
	t.Helper()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	var out []migrationConst
	fset := token.NewFileSet()
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, f, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", f, err)
		}
		for _, d := range file.Decls {
			gd, ok := d.(*ast.GenDecl)
			if !ok || gd.Tok != token.CONST {
				continue
			}
			for _, spec := range gd.Specs {
				vs := spec.(*ast.ValueSpec)
				for i, id := range vs.Names {
					if !strings.HasSuffix(id.Name, "Migration") || i >= len(vs.Values) {
						continue
					}
					lit, ok := vs.Values[i].(*ast.BasicLit)
					if !ok || lit.Kind != token.INT {
						continue
					}
					v, err := strconv.Atoi(lit.Value)
					if err != nil {
						continue
					}
					out = append(out, migrationConst{id.Name, v, fset.Position(id.Pos()).String()})
				}
			}
		}
	}
	return out
}

// duplicateMigrationNumbers reports each pair of constants sharing a value.
func duplicateMigrationNumbers(cs []migrationConst) []string {
	byValue := map[int][]migrationConst{}
	for _, c := range cs {
		byValue[c.value] = append(byValue[c.value], c)
	}
	var msgs []string
	for v, group := range byValue {
		if len(group) < 2 {
			continue
		}
		var parts []string
		for _, c := range group {
			parts = append(parts, fmt.Sprintf("%s (%s)", c.name, c.where))
		}
		sort.Strings(parts)
		msgs = append(msgs, fmt.Sprintf("migration number %d is claimed by both %s", v, strings.Join(parts, " and ")))
	}
	sort.Strings(msgs)
	return msgs
}

// outOfRangeMigrationNumbers reports constants and step keys outside
// 1..slots, naming the source of each.
func outOfRangeMigrationNumbers(cs []migrationConst, steps []int, slots int) []string {
	var msgs []string
	for _, c := range cs {
		if c.value < 1 || c.value > slots {
			msgs = append(msgs, fmt.Sprintf("constant %s (%s) = %d has no slot in the migrations slice (1..%d)", c.name, c.where, c.value, slots))
		}
	}
	for _, k := range steps {
		if k < 1 || k > slots {
			msgs = append(msgs, fmt.Sprintf("migrationSteps key %d (store.go) has no slot in the migrations slice (1..%d)", k, slots))
		}
	}
	sort.Strings(msgs)
	return msgs
}

func TestMigrationNumbersUnique(t *testing.T) {
	cs := namedMigrationConstants(t)
	if len(cs) == 0 {
		t.Fatal("found no *Migration constants; the AST scan is broken")
	}
	tests := []struct {
		name string
		in   []migrationConst
		want int
	}{
		{"none", nil, 0},
		{"distinct", []migrationConst{{"aMigration", 1, "a.go:1"}, {"bMigration", 2, "b.go:1"}}, 0},
		{"collision", []migrationConst{{"aMigration", 60, "a.go:1"}, {"bMigration", 60, "b.go:1"}}, 1},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := duplicateMigrationNumbers(tc.in); len(got) != tc.want {
				t.Fatalf("got %v, want %d", got, tc.want)
			}
		})
	}
	for _, m := range duplicateMigrationNumbers(cs) {
		t.Error(m)
	}
}

func TestMigrationNumbersInRange(t *testing.T) {
	tests := []struct {
		name  string
		cs    []migrationConst
		steps []int
		slots int
		want  int
	}{
		{"ok", []migrationConst{{"aMigration", 3, "a.go:1"}}, []int{1, 3}, 3, 0},
		{"step past end", nil, []int{4}, 3, 1},
		{"step zero", nil, []int{0}, 3, 1},
		{"const past end", []migrationConst{{"aMigration", 4, "a.go:1"}}, nil, 3, 1},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := outOfRangeMigrationNumbers(tc.cs, tc.steps, tc.slots); len(got) != tc.want {
				t.Fatalf("got %v, want %d", got, tc.want)
			}
		})
	}
	var keys []int
	for k := range migrationSteps {
		keys = append(keys, k)
	}
	for _, m := range outOfRangeMigrationNumbers(namedMigrationConstants(t), keys, len(migrations)) {
		t.Error(m)
	}
}
