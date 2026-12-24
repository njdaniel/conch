package server

// The state-class lint (multi-community P2-02, issue #3278; ADR-024
// Decision 5, design 02 section 2.8).
//
// A cell is a server.Server over one community's store, and several run in
// one process. Every piece of process state must therefore be classified:
//
//   - per_cell: constructed per community, never reachable from another.
//   - shared: takes the community explicitly and holds no keyed state across
//     communities.
//   - instance_budget: one host budget, keyed by (community, id), with a fair
//     share per community.
//   - immutable: never written after initialization (lookup tables, pure
//     values).
//   - test_hook: a package var a test replaces; only _test.go files assign it.
//
// The test parses every non-test file under internal/server (the root package
// and each subpackage), internal/cellhost and internal/fairshare, lists the package-level vars
// and the fields of server.Server and cellhost.Host, and compares them with
// testdata/stateclass.txt. It fails,
// naming the item, for an item with no row and for a row with no item. Error
// sentinels and regexp.MustCompile values are immutable automatically.

import (
	"bufio"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

var stateClasses = map[string]bool{
	"per_cell": true, "shared": true, "instance_budget": true,
	"immutable": true, "test_hook": true,
}

// stateItem is one package-level var or one Server field.
type stateItem struct {
	key  string // "<package>.<name>" or "server.Server.<field>"
	auto bool   // recognized as immutable without a row
}

// stateRow is one parsed table line.
type stateRow struct {
	class, reason string
	line          int
}

// scanState walks root (a package directory tree) and returns the items and
// the non-test assignments to each package var, by item key. Directories named
// testdata are skipped.
func scanState(root string) (items map[string]stateItem, assigns map[string][]string, err error) {
	items = map[string]stateItem{}
	assigns = map[string][]string{}
	fset := token.NewFileSet()
	err = filepath.WalkDir(root, func(path string, d os.DirEntry, werr error) error {
		if werr != nil {
			return werr
		}
		if d.IsDir() {
			if d.Name() == "testdata" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		f, perr := parser.ParseFile(fset, path, nil, 0)
		if perr != nil {
			return perr
		}
		rel, _ := filepath.Rel(root, filepath.Dir(path))
		pkg := f.Name.Name
		if rel != "." {
			pkg = filepath.ToSlash(rel)
		}
		for _, decl := range f.Decls {
			gd, ok := decl.(*ast.GenDecl)
			if !ok {
				continue
			}
			for _, spec := range gd.Specs {
				switch s := spec.(type) {
				case *ast.ValueSpec:
					if gd.Tok != token.VAR {
						continue
					}
					for i, id := range s.Names {
						if id.Name == "_" {
							continue
						}
						var val ast.Expr
						if len(s.Values) == len(s.Names) {
							val = s.Values[i]
						}
						items[pkg+"."+id.Name] = stateItem{key: pkg + "." + id.Name, auto: isImmutableInit(val)}
					}
				case *ast.TypeSpec:
					st, ok := s.Type.(*ast.StructType)
					if !ok || !stateStructs[pkg+"."+s.Name.Name] || rel != "." {
						continue
					}
					prefix := pkg + "." + s.Name.Name + "."
					for _, fld := range st.Fields.List {
						for _, id := range fld.Names {
							k := prefix + id.Name
							items[k] = stateItem{key: k}
						}
						if len(fld.Names) == 0 { // embedded field
							k := prefix + exprName(fld.Type)
							items[k] = stateItem{key: k}
						}
					}
				}
			}
		}
		// Writes to package vars anywhere in this non-test file: x = v,
		// x++, m[k] = v and delete(m, k). A write inside a func literal passed
		// to a sync.Once Do is the one initialization write and is not counted.
		record := func(e ast.Expr, pos token.Pos) {
			for {
				ix, ok := e.(*ast.IndexExpr)
				if !ok {
					break
				}
				e = ix.X
			}
			if id, ok := e.(*ast.Ident); ok {
				assigns[pkg+"."+id.Name] = append(assigns[pkg+"."+id.Name], fset.Position(pos).String())
			}
		}
		walk := func(root ast.Node) {
			ast.Inspect(root, func(n ast.Node) bool {
				switch x := n.(type) {
				case *ast.CallExpr:
					if sel, ok := x.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Do" && len(x.Args) == 1 {
						if _, lit := x.Args[0].(*ast.FuncLit); lit {
							return false // once-guarded initialization
						}
					}
					if id, ok := x.Fun.(*ast.Ident); ok && id.Name == "delete" && len(x.Args) == 2 {
						record(x.Args[0], x.Pos())
					}
				case *ast.AssignStmt:
					if x.Tok == token.DEFINE {
						return true
					}
					for _, l := range x.Lhs {
						record(l, x.Pos())
					}
				case *ast.IncDecStmt:
					record(x.X, x.Pos())
				}
				return true
			})
		}
		walk(f)
		return nil
	})
	return items, assigns, err
}

func exprName(e ast.Expr) string {
	switch x := e.(type) {
	case *ast.StarExpr:
		return exprName(x.X)
	case *ast.SelectorExpr:
		return x.Sel.Name
	case *ast.Ident:
		return x.Name
	case *ast.IndexExpr: // Foo[T]
		return exprName(x.X)
	case *ast.IndexListExpr: // Foo[K, V]
		return exprName(x.X)
	}
	return "?"
}

// isImmutableInit recognizes error sentinels (errors.New, a schema.Error
// literal) and regexp.MustCompile values.
func isImmutableInit(e ast.Expr) bool {
	switch x := e.(type) {
	case *ast.CallExpr:
		if sel, ok := x.Fun.(*ast.SelectorExpr); ok {
			if p, ok := sel.X.(*ast.Ident); ok {
				return (p.Name == "errors" && sel.Sel.Name == "New") ||
					(p.Name == "regexp" && sel.Sel.Name == "MustCompile")
			}
		}
	case *ast.CompositeLit:
		if sel, ok := x.Type.(*ast.SelectorExpr); ok {
			if p, ok := sel.X.(*ast.Ident); ok {
				return p.Name == "schema" && sel.Sel.Name == "Error"
			}
		}
	case *ast.UnaryExpr:
		if x.Op == token.AND {
			return isImmutableInit(x.X)
		}
	}
	return false
}

func parseStateTable(text string) (map[string]stateRow, []string) {
	rows := map[string]stateRow{}
	var problems []string
	sc := bufio.NewScanner(strings.NewReader(text))
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 3 {
			problems = append(problems, fmt.Sprintf("table line %d: want `<package>.<name> <class> <reason>`: %q", n, line))
			continue
		}
		if !stateClasses[fields[1]] {
			problems = append(problems, fmt.Sprintf("table line %d: %s has unknown class %q", n, fields[0], fields[1]))
			continue
		}
		if _, dup := rows[fields[0]]; dup {
			problems = append(problems, fmt.Sprintf("table line %d: duplicate row for %s", n, fields[0]))
			continue
		}
		rows[fields[0]] = stateRow{class: fields[1], reason: strings.Join(fields[2:], " "), line: n}
	}
	return rows, problems
}

// stateStructs are the types whose fields the lint lists: the state each
// cell holds (server.Server) and the state of the host that runs them
// (cellhost.Host, issue #3281).
var stateStructs = map[string]bool{"server.Server": true, "cellhost.Host": true}

// checkStateClass returns every violation of the rule for the trees at
// roots, together, against the table text.
func checkStateClass(roots []string, table string) ([]string, error) {
	items := map[string]stateItem{}
	assigns := map[string][]string{}
	for _, root := range roots {
		got, gotAssigns, err := scanState(root)
		if err != nil {
			return nil, err
		}
		for k, v := range got {
			items[k] = v
		}
		for k, v := range gotAssigns {
			assigns[k] = append(assigns[k], v...)
		}
	}
	rows, problems := parseStateTable(table)
	for key, it := range items {
		row, ok := rows[key]
		switch {
		case !ok && !it.auto:
			problems = append(problems, fmt.Sprintf("%s: not classified; add a row to testdata/stateclass.txt", key))
		case ok && it.auto && row.class != "immutable":
			problems = append(problems, fmt.Sprintf("%s: an error sentinel or compiled regexp must be immutable, not %s", key, row.class))
		}
	}
	for key, row := range rows {
		if _, ok := items[key]; !ok {
			problems = append(problems, fmt.Sprintf("%s: row at line %d names an item that no longer exists", key, row.line))
		}
		if row.class == "test_hook" || row.class == "immutable" {
			for _, pos := range assigns[key] {
				problems = append(problems, fmt.Sprintf("%s: %s written in a non-test file at %s", key, row.class, pos))
			}
		}
	}
	sort.Strings(problems)
	return problems, nil
}

// stateClassRoots are the trees the lint walks, checked together against
// the one table.
var stateClassRoots = []string{".", "../cellhost", "../fairshare"}

func TestStateClassTable(t *testing.T) {
	table, err := os.ReadFile(filepath.Join("testdata", "stateclass.txt"))
	if err != nil {
		t.Fatal(err)
	}
	problems, err := checkStateClass(stateClassRoots, string(table))
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range problems {
		t.Error(p)
	}
}

// TestStateClassLintCatchesEachCase proves the lint on a synthetic package:
// one unclassified var, one stale row, one sentinel, one test hook assigned
// outside a test.
func TestStateClassLintCatchesEachCase(t *testing.T) {
	const root = "testdata/stateclass_synth"
	tests := []struct {
		name  string
		table string
		want  []string // substrings; every one must appear, in order of problems
		none  []string // substrings that must not appear
	}{
		{
			name:  "unclassified var is named",
			table: "synth.hook test_hook a test replaces it\nsynth.Gone shared stale\n",
			want:  []string{"synth.counter: not classified"},
		},
		{
			name:  "stale row is named",
			table: "synth.counter per_cell x\nsynth.hook test_hook y\nsynth.Gone shared stale\n",
			want:  []string{"synth.Gone: row at line 3 names an item that no longer exists"},
		},
		{
			name:  "sentinel and regexp need no row",
			table: "synth.counter per_cell x\nsynth.hook test_hook y\n",
			none:  []string{"synth.ErrSentinel", "synth.re", "synth.schemaErr"},
		},
		{
			name:  "test hook assigned outside a test",
			table: "synth.counter per_cell x\nsynth.hook test_hook y\n",
			want:  []string{"synth.hook: test_hook written in a non-test file"},
		},
		{
			name:  "sentinel given another class",
			table: "synth.counter per_cell x\nsynth.hook test_hook y\nsynth.ErrSentinel shared z\n",
			want:  []string{"synth.ErrSentinel: an error sentinel or compiled regexp must be immutable"},
		},
		{
			name:  "unknown class and short row",
			table: "synth.counter bogus x\nsynth.hook\n",
			want:  []string{"unknown class", "want `<package>.<name> <class> <reason>`"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := checkStateClass([]string{root}, tc.table)
			if err != nil {
				t.Fatal(err)
			}
			all := strings.Join(got, "\n")
			for _, w := range tc.want {
				if !strings.Contains(all, w) {
					t.Errorf("missing %q in:\n%s", w, all)
				}
			}
			for _, n := range tc.none {
				if strings.Contains(all, n) {
					t.Errorf("unexpected %q in:\n%s", n, all)
				}
			}
		})
	}
}

// TestStateClassBudgetRows pins the instance_budget rows to design 02 section
// 2.8's list. A change to the list is a design change: update 02 and raise it
// on #3277.
func TestStateClassBudgetRows(t *testing.T) {
	table, err := os.ReadFile(filepath.Join("testdata", "stateclass.txt"))
	if err != nil {
		t.Fatal(err)
	}
	rows, _ := parseStateTable(string(table))
	var got []string
	for k, r := range rows {
		if r.class == "instance_budget" {
			got = append(got, k)
		}
	}
	sort.Strings(got)
	want := []string{
		// The admission budget (design 10 section 10.6, issue #3285).
		"cellhost.Host.admission",
		"server.Server.avatarSlots",
		"server.Server.connLogs",
		"server.Server.inviteLimits",
		"server.Server.logins",
		"server.Server.mcpLargeSlots",
		"server.Server.passwords",
		"server.Server.pushSender",
		"server.Server.recoveryLimits",
		"server.Server.setupLimits",
		"server.Server.sockets",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("instance_budget rows differ from 02 section 2.8:\n got %v\nwant %v", got, want)
	}
}
