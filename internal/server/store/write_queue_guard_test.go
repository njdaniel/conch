package store

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// poolUsers are the functions that may do to the pool (Store.db) what
// checkPoolWrites forbids everywhere else, and why.
var poolUsers = map[string]string{
	"immediateTxInTurn": "takes a connection for the transaction whose turn it is",
	"writeInTurn":       "is the helper for plain writes",
	"withReadTx":        "opens a deferred transaction that is always rolled back",
	"applyMigration":    "runs in Open, before anybody else has the store",
}

// turnUsers are the functions that may call each half of a write themselves:
// taking a turn, which must be deferred back, and the transaction that needs
// one. Everybody else uses withImmediateTx, writeInTurn or execWrite.
var turnUsers = map[string][]string{
	"takeWriteTurn":     {"withImmediateTx", "messageInTurn", "writeInTurn", "reactionWrite"},
	"immediateTxInTurn": {"withImmediateTx", "messageInTurn", "reactionWrite"},
}

// txHelpers run the function literal they are given inside a transaction or
// a turn, where a method that takes a turn would wait for itself, or hold a
// read's connection while it waits.
var txHelpers = []string{"withImmediateTx", "withMessageTx", "immediateTxInTurn", "writeInTurn", "readTx", "withReadTx"}

// writeSQL matches a string that holds a statement which writes. The words
// are looked for as SQL spells them here, in capitals.
var writeSQL = regexp.MustCompile(`\b(INSERT\s+(OR\s+\w+\s+)?INTO|REPLACE\s+INTO|UPDATE\s+\w+\s+SET|DELETE\s+FROM|(CREATE|DROP|ALTER)\s+(TABLE|INDEX|TRIGGER))\b`)

// checkPoolWrites returns each place in files where a write reaches the pool
// without standing in line (issue #3629):
//
//   - a method of the pool that may write or hands out a connection: only
//     reads, Ping, Close and the pool's own settings are free;
//   - a transaction that is not ReadOnly;
//   - a query on the pool whose SQL writes (INSERT … RETURNING);
//   - the pool given to a function that writes, itself or through another;
//   - a turn taken, or a transaction begun without one, outside turnUsers;
//   - a function that takes a turn, itself or through another, called inside
//     a function literal given to one of txHelpers.
//
// Functions are told apart by name alone, which errs towards refusing.
func checkPoolWrites(fset *token.FileSet, files []*ast.File) []string {
	type fn struct {
		writes bool
		waits  bool // takes a turn
		calls  map[string]bool
	}
	fns := map[string]*fn{}
	writingNames := map[string]bool{} // constants and variables that hold SQL which writes
	holdsWrite := func(n ast.Node) bool {
		found := false
		ast.Inspect(n, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.BasicLit:
				if x.Kind == token.STRING {
					if v, err := strconv.Unquote(x.Value); err == nil && writeSQL.MatchString(v) {
						found = true
					}
				}
			case *ast.Ident:
				found = found || writingNames[x.Name]
			}
			return !found
		})
		return found
	}
	for _, f := range files {
		ast.Inspect(f, func(n ast.Node) bool {
			if v, ok := n.(*ast.ValueSpec); ok {
				for i, value := range v.Values {
					if _, isLit := value.(*ast.FuncLit); !isLit && i < len(v.Names) && holdsWrite(value) {
						writingNames[v.Names[i].Name] = true
					}
				}
			}
			return true
		})
	}
	for _, f := range files {
		for _, d := range f.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			info := fns[fd.Name.Name]
			if info == nil {
				info = &fn{calls: map[string]bool{}}
				fns[fd.Name.Name] = info
			}
			info.writes = info.writes || holdsWrite(fd.Body)
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				if c, ok := n.(*ast.CallExpr); ok {
					name := calledName(c)
					info.calls[name] = true
					info.writes = info.writes || name == "ExecContext" || name == "Exec"
					info.waits = info.waits || name == "takeWriteTurn"
				}
				return true
			})
		}
	}
	for changed := true; changed; {
		changed = false
		for _, info := range fns {
			for name := range info.calls {
				callee := fns[name]
				if callee == nil {
					continue
				}
				if !info.writes && callee.writes {
					info.writes, changed = true, true
				}
				if !info.waits && callee.waits {
					info.waits, changed = true, true
				}
			}
		}
	}

	free := []string{"PingContext", "Close", "Stats", "SetMaxOpenConns", "SetMaxIdleConns", "SetConnMaxIdleTime"}
	var bad []string
	for _, f := range files {
		for _, d := range f.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok || fd.Body == nil || poolUsers[fd.Name.Name] != "" {
				continue
			}
			report := func(n ast.Node, what string) {
				bad = append(bad, fmt.Sprintf("%s: %s %s", fset.Position(n.Pos()), fd.Name.Name, what))
			}
			known := map[ast.Node]bool{} // uses of the pool that were judged
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					if isPool(n) && !known[n] {
						report(n, "keeps the pool under another name, where this check cannot follow it")
					}
					return true
				}
				name := calledName(call)
				if users, ok := turnUsers[name]; ok && !slices.Contains(users, fd.Name.Name) {
					report(call, "calls "+name+" itself")
				}
				if slices.Contains(txHelpers, name) {
					for _, a := range call.Args {
						if lit, ok := a.(*ast.FuncLit); ok {
							ast.Inspect(lit, func(n ast.Node) bool {
								if c, ok := n.(*ast.CallExpr); ok {
									if callee := fns[calledName(c)]; callee != nil && callee.waits {
										report(c, "calls "+calledName(c)+", which takes a turn, inside "+name)
									}
								}
								return true
							})
						}
					}
				}
				if sel, ok := call.Fun.(*ast.SelectorExpr); ok && isPool(sel.X) {
					known[sel.X] = true
					switch name := sel.Sel.Name; {
					case slices.Contains(free, name):
					case name == "BeginTx":
						if !readOnlyTx(call) {
							report(call, "begins a transaction on the pool that is not ReadOnly")
						}
					case name == "QueryContext" || name == "QueryRowContext":
						for _, a := range call.Args {
							if holdsWrite(a) {
								report(call, "writes through a query on the pool")
							}
						}
					default:
						report(call, "calls "+name+" on the pool")
					}
				}
				for _, a := range call.Args {
					if isPool(a) {
						known[a] = true
						if callee := fns[calledName(call)]; callee == nil || callee.writes {
							report(call, "gives the pool to "+calledName(call)+", which writes")
						}
					}
				}
				return true
			})
		}
	}
	return bad
}

// isPool reports whether n is a selection of a field named db: s.db.
func isPool(n ast.Node) bool {
	sel, ok := n.(*ast.SelectorExpr)
	return ok && sel.Sel.Name == "db"
}

func calledName(c *ast.CallExpr) string {
	switch f := c.Fun.(type) {
	case *ast.Ident:
		return f.Name
	case *ast.SelectorExpr:
		return f.Sel.Name
	}
	return ""
}

// readOnlyTx reports whether a BeginTx call asks for a ReadOnly transaction.
func readOnlyTx(call *ast.CallExpr) bool {
	found := false
	for _, a := range call.Args {
		ast.Inspect(a, func(n ast.Node) bool {
			if kv, ok := n.(*ast.KeyValueExpr); ok {
				k, _ := kv.Key.(*ast.Ident)
				v, _ := kv.Value.(*ast.Ident)
				found = found || k != nil && v != nil && k.Name == "ReadOnly" && v.Name == "true"
			}
			return true
		})
	}
	return found
}

// TestWritesStandInLine: no write of the store goes to the pool directly.
// Use withImmediateTx for a transaction, and execWrite or writeInTurn for a
// single statement.
func TestWritesStandInLine(t *testing.T) {
	names, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	var files []*ast.File
	for _, name := range names {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, f)
	}
	for _, b := range checkPoolWrites(fset, files) {
		t.Error(b)
	}
	for name := range poolUsers {
		if !slices.ContainsFunc(files, func(f *ast.File) bool {
			return slices.ContainsFunc(f.Decls, func(d ast.Decl) bool {
				fd, ok := d.(*ast.FuncDecl)
				return ok && fd.Name.Name == name
			})
		}) {
			t.Errorf("poolUsers names %s, which does not exist", name)
		}
	}
}

// TestCheckPoolWrites holds the check itself to what it must find and what it
// must leave alone.
func TestCheckPoolWrites(t *testing.T) {
	const common = `package store
const insertSQL = "INSERT INTO t (a) VALUES (1) RETURNING a"
func readTx(ctx any, q execer) error { return q.QueryRowContext(ctx, "SELECT updated_at FROM t") }
func writeTx(ctx any, q execer) error { _, err := q.ExecContext(ctx, "x"); return err }
func returningTx(ctx any, q execer) error { return q.QueryRowContext(ctx, insertSQL) }
func throughTx(ctx any, q execer) error { return writeTx(ctx, q) }
func (s *Store) takeWriteTurn(ctx any) (func(), error) { return nil, nil }
func (s *Store) withImmediateTx(ctx any, fn any) error { done, _ := s.takeWriteTurn(ctx); defer done(); return s.immediateTxInTurn(ctx, fn) }
func (s *Store) Append(ctx any) error { return s.withImmediateTx(ctx, nil) }
func (s *Store) nameTx(ctx any, q execer) error { return writeTx(ctx, q) }
func (s *Store) f(ctx any) {
`
	tests := []struct{ name, body, want string }{
		{"a read", "s.db.QueryContext(ctx, `SELECT a FROM t`)", ""},
		{"a read-only transaction", "s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})", ""},
		{"the pool to a function that reads", "readTx(ctx, s.db)", ""},
		{"a plain write in line", "s.execWrite(ctx, `DELETE FROM t`)", ""},
		{"a write in line", "s.writeInTurn(ctx, func(db execer) error { return writeTx(ctx, db) })", ""},
		{"exec", "s.db.ExecContext(ctx, `DELETE FROM t`)", "calls ExecContext on the pool"},
		{"exec inside a function literal", "func() { s.db.ExecContext(ctx, `x`) }()", "calls ExecContext on the pool"},
		{"exec on another store", "other.store.db.Exec(`x`)", "calls Exec on the pool"},
		{"a connection", "s.db.Conn(ctx)", "calls Conn on the pool"},
		{"a prepared statement", "s.db.PrepareContext(ctx, `x`)", "calls PrepareContext on the pool"},
		{"a transaction", "s.db.BeginTx(ctx, nil)", "not ReadOnly"},
		{"a transaction asked for with false", "s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: false})", "not ReadOnly"},
		{"a returning insert", "s.db.QueryRowContext(ctx, `INSERT INTO t (a) VALUES (1) RETURNING a`).Scan(&x)", "writes through a query"},
		{"a returning insert by name", "s.db.QueryRowContext(ctx, insertSQL)", "writes through a query"},
		{"an update", "s.db.QueryRowContext(ctx, `UPDATE t SET a = 1 RETURNING a`)", "writes through a query"},
		{"the pool to a function that writes", "writeTx(ctx, s.db)", "gives the pool to writeTx"},
		{"the pool to a function that returns what it wrote", "returningTx(ctx, s.db)", "gives the pool to returningTx"},
		{"the pool to a function that writes through another", "throughTx(ctx, s.db)", "gives the pool to throughTx"},
		{"the pool to something unknown", "elsewhere.Run(s.db)", "gives the pool to Run"},
		{"a transaction without a turn", "s.immediateTxInTurn(ctx, nil)", "calls immediateTxInTurn itself"},
		{"a turn taken and dropped", "_, _ = s.takeWriteTurn(ctx)", "calls takeWriteTurn itself"},
		{"a write method inside a transaction", "s.withImmediateTx(ctx, func(tx execer) error { return s.Append(ctx) })", "calls Append, which takes a turn, inside withImmediateTx"},
		{"a write method inside a read", "s.readTx(ctx, func(tx execer) error { return s.Append(ctx) })", "calls Append, which takes a turn, inside readTx"},
		{"a method that writes in the caller's transaction", "s.withImmediateTx(ctx, func(tx execer) error { return s.nameTx(ctx, tx) })", ""},
		{"the pool under another name", "db := s.db; db.ExecContext(ctx, `x`)", "keeps the pool under another name"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fset := token.NewFileSet()
			f, err := parser.ParseFile(fset, "x.go", common+tt.body+"\n}\n", 0)
			if err != nil {
				t.Fatal(err)
			}
			got := checkPoolWrites(fset, []*ast.File{f})
			if tt.want == "" && len(got) != 0 || tt.want != "" && (len(got) != 1 || !strings.Contains(got[0], tt.want)) {
				t.Errorf("found %q, want %q", got, tt.want)
			}
		})
	}
}
