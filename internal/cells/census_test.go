package cells

// The T-M1 census: which store paths would each D2b approach touch?
//
// It parses the store package (non-test files) and classifies every
// top-level function by how it uses credentials:
//
//   - state: its own SQL reads or writes the credentials table (FROM, JOIN,
//     UPDATE, INSERT INTO, DELETE FROM credentials), or it uses an SQL
//     fragment that does (currentAuthSQL, liveCredentialWhere, ...).
//   - key: its SQL names a credential_id column but never the credentials
//     table: the id is an opaque key in a community table.
//
// Approach (b), rewriting the paths to take credentials from the instance
// database, must change every state function (the credentials table is no
// longer in the cell) and every exported method that reaches one (its
// caller now has to pass a credential context from instance.db), and it must
// rebuild every table with REFERENCES credentials(id). Approach (a), shadow
// rows, changes none of them: the cell keeps a credentials table whose rows
// are shadows. What (a) adds instead is in the cells package itself.
//
// Run with -v to print the lists the spike report quotes.

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

var (
	credTableRE = regexp.MustCompile(`(?is)\b(from|join|update|into|exists\s*\(\s*select\s+1\s+from)\s+credentials\b`)
	credKeyRE   = regexp.MustCompile(`(?i)\bcredential_id\b`)
	credFKRE    = regexp.MustCompile(`(?i)references\s+credentials\s*\(`)
	revokeRE    = regexp.MustCompile(`(?is)update\s+credentials\s+set\b[^;]*\brevoked_at\b`)
)

// sliceFiles are the store files of the spike's slice: sessions, push,
// voice holders and owner protection (disable.go holds the owner count).
var sliceFiles = map[string]bool{
	"sessions.go": true, "push_registrations.go": true, "voice.go": true, "disable.go": true,
}

type censusFunc struct {
	file, name string
	exported   bool
	state      bool // own SQL touches the credentials table
	key        bool // own SQL names credential_id only
	revokes    bool // own SQL revokes credentials (cell-originated revocation)
	migration  bool
	calls      map[string]bool
}

type census struct {
	funcs map[string]*censusFunc // by name (methods keyed by method name; store has no duplicates that matter here)
	fks   map[string]int         // file -> REFERENCES credentials count
}

func literalsOf(n ast.Node) string {
	var b strings.Builder
	ast.Inspect(n, func(n ast.Node) bool {
		if l, ok := n.(*ast.BasicLit); ok && l.Kind == token.STRING {
			b.WriteString(l.Value)
			b.WriteByte('\n')
		}
		return true
	})
	return b.String()
}

func identsOf(n ast.Node) map[string]bool {
	out := map[string]bool{}
	ast.Inspect(n, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.Ident:
			out[x.Name] = true
		case *ast.SelectorExpr:
			out[x.Sel.Name] = true
		}
		return true
	})
	return out
}

func takeCensus(t *testing.T, dir string) census {
	t.Helper()
	fset := token.NewFileSet()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	c := census{funcs: map[string]*censusFunc{}, fks: map[string]int{}}
	// fragments: top-level consts, vars and string-returning funcs whose
	// literals touch the credentials table.
	type frag struct {
		lits   string
		idents map[string]bool
	}
	frags := map[string]frag{}
	var files []*ast.File
	var names []string
	for _, e := range entries {
		n := e.Name()
		if !strings.HasSuffix(n, ".go") || strings.HasSuffix(n, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, filepath.Join(dir, n), nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, f)
		names = append(names, n)
		c.fks[n] = len(credFKRE.FindAllString(literalsOf(f), -1))
		for _, d := range f.Decls {
			switch d := d.(type) {
			case *ast.GenDecl:
				for _, s := range d.Specs {
					if vs, ok := s.(*ast.ValueSpec); ok {
						for _, id := range vs.Names {
							frags[id.Name] = frag{literalsOf(vs), identsOf(vs)}
						}
					}
				}
			case *ast.FuncDecl:
				if d.Recv == nil && d.Type.Results != nil && len(d.Type.Results.List) == 1 {
					if id, ok := d.Type.Results.List[0].Type.(*ast.Ident); ok && id.Name == "string" {
						frags[d.Name.Name] = frag{literalsOf(d.Body), identsOf(d.Body)}
					}
				}
			}
		}
	}
	// Fixed point over fragments.
	stateFrag := map[string]bool{}
	for changed := true; changed; {
		changed = false
		for name, f := range frags {
			if stateFrag[name] {
				continue
			}
			hit := credTableRE.MatchString(f.lits)
			for id := range f.idents {
				if id != name && stateFrag[id] {
					hit = true
				}
			}
			if hit {
				stateFrag[name] = true
				changed = true
			}
		}
	}
	for i, f := range files {
		for _, d := range f.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			lits := literalsOf(fd.Body)
			ids := identsOf(fd.Body)
			cf := &censusFunc{file: names[i], name: fd.Name.Name, exported: fd.Name.IsExported(), calls: ids,
				migration: strings.Contains(strings.ToLower(fd.Name.Name+names[i]), "migrat")}
			cf.state = credTableRE.MatchString(lits)
			for id := range ids {
				if stateFrag[id] && id != fd.Name.Name {
					cf.state = true
				}
			}
			cf.revokes = revokeRE.MatchString(lits)
			cf.key = !cf.state && credKeyRE.MatchString(lits)
			key := fd.Name.Name
			if fd.Recv != nil {
				key = "(*Store)." + fd.Name.Name
			}
			c.funcs[key] = cf
		}
	}
	return c
}

// reaches reports the functions that reach a state function through calls
// inside the package (by name), the state functions included.
func (c census) reaches() map[string]bool {
	byName := map[string][]string{}
	for k, f := range c.funcs {
		byName[f.name] = append(byName[f.name], k)
	}
	out := map[string]bool{}
	for k, f := range c.funcs {
		if f.state && !f.migration {
			out[k] = true
		}
	}
	for changed := true; changed; {
		changed = false
		for k, f := range c.funcs {
			if out[k] || f.migration {
				continue
			}
			for id := range f.calls {
				for _, callee := range byName[id] {
					if callee != k && out[callee] {
						out[k] = true
						changed = true
					}
				}
				if out[k] {
					break
				}
			}
		}
	}
	return out
}

type censusCounts struct {
	stateFuncs, keyFuncs, revokeFuncs, exportedReaching, fkRefs, stateFiles int
	sliceState, sliceKey, sliceExportedReaching, revokers, stateFileList    []string
	serverCallers                                                           []string
}

func countCensus(t *testing.T) censusCounts {
	t.Helper()
	c := takeCensus(t, filepath.Join("..", "server", "store"))
	var out censusCounts
	files := map[string]bool{}
	reach := c.reaches()
	for k, f := range c.funcs {
		if f.migration {
			continue
		}
		if f.state {
			out.stateFuncs++
			files[f.file] = true
			if sliceFiles[f.file] {
				out.sliceState = append(out.sliceState, f.file+": "+k)
			}
		}
		if f.key {
			out.keyFuncs++
			if sliceFiles[f.file] {
				out.sliceKey = append(out.sliceKey, f.file+": "+k)
			}
		}
		if f.revokes {
			out.revokeFuncs++
			out.revokers = append(out.revokers, f.file+": "+k)
		}
		if f.exported && reach[k] {
			out.exportedReaching++
			if sliceFiles[f.file] {
				out.sliceExportedReaching = append(out.sliceExportedReaching, f.file+": "+k)
			}
		}
	}
	out.stateFiles = len(files)
	for f := range files {
		out.stateFileList = append(out.stateFileList, f)
	}
	sort.Strings(out.stateFileList)
	sort.Strings(out.revokers)
	for _, n := range c.fks {
		out.fkRefs += n
	}
	// internal/server functions that call an exported store method reaching
	// credential state: under (b) each must obtain and pass a credential
	// context from instance.db.
	exported := map[string]bool{}
	for k, f := range c.funcs {
		if f.exported && reach[k] && strings.HasPrefix(k, "(*Store).") {
			exported[f.name] = true
		}
	}
	srv := takeServerCallers(t, filepath.Join("..", "server"), exported)
	out.serverCallers = srv
	sort.Strings(out.sliceState)
	sort.Strings(out.sliceKey)
	sort.Strings(out.sliceExportedReaching)
	return out
}

func takeServerCallers(t *testing.T, dir string, methods map[string]bool) []string {
	t.Helper()
	fset := token.NewFileSet()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		n := e.Name()
		if !strings.HasSuffix(n, ".go") || strings.HasSuffix(n, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, filepath.Join(dir, n), nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range f.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			hit := false
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				se, ok := n.(*ast.SelectorExpr)
				if !ok || !methods[se.Sel.Name] {
					return true
				}
				if inner, ok := se.X.(*ast.SelectorExpr); ok && inner.Sel.Name == "store" {
					hit = true
				}
				return !hit
			})
			if hit {
				out = append(out, n+": "+fd.Name.Name)
			}
		}
	}
	sort.Strings(out)
	return out
}

// TestCredentialPathCensus is the T-M1 measurement. Its floors pin the
// shape of today's store so a refactor that moves credential SQL out of
// sight fails here instead of silently shrinking the count.
func TestCredentialPathCensus(t *testing.T) {
	got := countCensus(t)
	t.Logf("store functions whose own SQL reads or writes credentials (state): %d, in %d files", got.stateFuncs, got.stateFiles)
	t.Logf("store functions using credential_id only as a key: %d", got.keyFuncs)
	t.Logf("store functions that revoke credentials (cell-originated revocations): %d", got.revokeFuncs)
	t.Logf("exported store methods reaching credential state: %d", got.exportedReaching)
	t.Logf("REFERENCES credentials(id) in DDL: %d", got.fkRefs)
	t.Logf("internal/server functions calling those methods: %d", len(got.serverCallers))
	t.Logf("slice state functions (%d):\n  %s", len(got.sliceState), strings.Join(got.sliceState, "\n  "))
	t.Logf("slice key-only functions (%d):\n  %s", len(got.sliceKey), strings.Join(got.sliceKey, "\n  "))
	t.Logf("slice exported methods reaching state (%d):\n  %s", len(got.sliceExportedReaching), strings.Join(got.sliceExportedReaching, "\n  "))
	t.Logf("files with state SQL: %s", strings.Join(got.stateFileList, " "))
	t.Logf("cell-originated revocations (%d):\n  %s", len(got.revokers), strings.Join(got.revokers, "\n  "))
	sliceServer := 0
	for _, c := range got.serverCallers {
		for _, f := range []string{"sessions.go", "push_registrations.go", "voice", "disable"} {
			if strings.HasPrefix(c, f) {
				sliceServer++
				break
			}
		}
	}
	t.Logf("internal/server callers in slice files (sessions, push_registrations, voice*, disable*): %d", sliceServer)
	if testing.Verbose() && os.Getenv("CENSUS_SERVER") != "" {
		t.Logf("internal/server callers:\n  %s", strings.Join(got.serverCallers, "\n  "))
	}
	if got.stateFuncs < 20 || got.fkRefs < 8 || len(got.sliceState) < 5 {
		t.Fatalf("census floor broken: %+v", got)
	}
}
