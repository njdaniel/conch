// Package gameipc holds the rules that all programs under e2e/gameipc keep.
// They read the source, so they run on Linux too, whatever the files are built
// for.
package gameipc

import (
	"go/build/constraint"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const (
	module = "github.com/njdaniel/conch/"
	here   = module + "e2e/gameipc/"
)

// file is one Go file: its place below the folder that was searched, what it
// imports and what it is built for.
type file struct {
	path    string
	imports []string
	build   string
}

func (f file) in(dir string) bool { return strings.HasPrefix(f.path, dir+"/") }
func (f file) test() bool         { return strings.HasSuffix(f.path, "_test.go") }

func goFiles(t *testing.T, root string) []file {
	t.Helper()
	var all []file
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") {
			return nil
		}
		parsed, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly|parser.ParseComments)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		f := file{path: filepath.ToSlash(rel)}
		for _, i := range parsed.Imports {
			name, err := strconv.Unquote(i.Path.Value)
			if err != nil {
				return err
			}
			f.imports = append(f.imports, name)
		}
		for _, group := range parsed.Comments {
			for _, c := range group.List {
				if constraint.IsGoBuild(c.Text) && c.Pos() < parsed.Package {
					f.build = strings.TrimPrefix(c.Text, "//go:build ")
				}
			}
		}
		all = append(all, f)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(all) == 0 {
		t.Fatalf("no Go file below %s", root)
	}
	return all
}

func TestUnsafeStandsInOnePackage(t *testing.T) {
	found := false
	for _, f := range goFiles(t, ".") {
		if !slices.Contains(f.imports, "unsafe") {
			continue
		}
		found = true
		if !f.in("winmem") {
			t.Errorf("%s imports unsafe; only winmem may", f.path)
		}
	}
	if !found {
		t.Error("winmem doesn't import unsafe, so this test looks in the wrong place")
	}
}

func TestOnlyWinmemCallsWindows(t *testing.T) {
	for _, f := range goFiles(t, ".") {
		for _, i := range f.imports {
			if (i == "syscall" || strings.HasPrefix(i, "golang.org/x/sys")) && !f.in("winmem") && !f.test() {
				t.Errorf("%s imports %s; only winmem may", f.path, i)
			}
		}
	}
}

// The test server shares only winmem with the fake game, so that a wrong
// position can't stand on both sides.
func TestTestserverStandsAlone(t *testing.T) {
	seen := 0
	for _, f := range goFiles(t, ".") {
		if !f.in("testserver") {
			continue
		}
		seen++
		for _, i := range f.imports {
			if strings.HasPrefix(i, module) && i != here+"winmem" {
				t.Errorf("%s imports %s; the test server may use only winmem", f.path, i)
			}
		}
	}
	if seen == 0 {
		t.Error("no file of the test server found")
	}
}

func TestStepsKnowNoWindows(t *testing.T) {
	for _, f := range goFiles(t, ".") {
		if (f.in("fakegame/game") || f.in("fakegame/layout")) && slices.Contains(f.imports, here+"winmem") {
			t.Errorf("%s imports winmem; the steps have to run on Linux too", f.path)
		}
	}
	for _, f := range goFiles(t, "winmem") {
		for _, i := range f.imports {
			if strings.HasPrefix(i, module) {
				t.Errorf("winmem/%s imports %s; winmem knows nothing of its callers", f.path, i)
			}
		}
	}
}

// Everything that touches Windows' objects builds only for 64-bit Windows.
func TestBuildsOnlyFor64BitWindows(t *testing.T) {
	for _, f := range goFiles(t, ".") {
		program := !f.in("fakegame/game") && !f.in("fakegame/layout") && (f.in("fakegame") || f.in("testserver") || f.in("winmem"))
		if program && f.path != "winmem/doc.go" && f.build != "windows && amd64" {
			t.Errorf("%s is built for %q, want windows && amd64", f.path, f.build)
		}
	}
}

// Nothing outside uses these packages: not Conch, and not the adapter.
func TestNobodyElseUsesThese(t *testing.T) {
	root := filepath.Join("..", "..")
	for _, dir := range []string{"cmd", "internal", "pkg", "e2e", "scripts"} {
		for _, f := range goFiles(t, filepath.Join(root, dir)) {
			if dir == "e2e" && f.in("gameipc") {
				continue
			}
			for _, i := range f.imports {
				if strings.HasPrefix(i, here) {
					t.Errorf("%s/%s imports %s", dir, f.path, i)
				}
			}
		}
	}
}

// No release, installer or image contains the programs: nothing that builds or
// packs one names them, and none of it builds every package into a folder.
func TestNotInARelease(t *testing.T) {
	root := filepath.Join("..", "..")
	// These name the folder only to test it or to say where it is tested.
	allowed := []string{".github/workflows/ci.yml", "Makefile"}
	names := regexp.MustCompile(`gameipc|fakegame|testserver\b`)
	everything := regexp.MustCompile(`go (build|install)\b.*\./\.\.\.`)
	looked := 0
	for _, place := range []string{".github", "ci", "ops", "scripts", "desktop/build", "desktop/package.json", "Makefile"} {
		err := filepath.WalkDir(filepath.Join(root, filepath.FromSlash(place)), func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() || d.Type()&fs.ModeSymlink != 0 {
				return nil
			}
			rel, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			rel = filepath.ToSlash(rel)
			b, err := os.ReadFile(path) // #nosec G304 G122 -- a file of this repository
			if err != nil {
				return err
			}
			looked++
			if !slices.Contains(allowed, rel) && !strings.HasPrefix(rel, "scripts/ci-gate-verdict") && names.Match(b) {
				t.Errorf("%s names the test programs of e2e/gameipc", rel)
			}
			if strings.HasPrefix(rel, ".github/") && everything.Match(b) {
				t.Errorf("%s builds every package, these programs too", rel)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if looked < 10 {
		t.Errorf("only %d files looked at", looked)
	}
}
