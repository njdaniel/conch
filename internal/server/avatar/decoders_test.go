package avatar

import (
	"bytes"
	"errors"
	"go/parser"
	"go/token"
	"image"
	"image/color"
	"io/fs"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/njdaniel/conch/internal/server/avatar/avatartest"
)

// The server decodes exactly two image formats (avatars.md §3.2, §7 O3).
// Go registers a decoder with image.Decode by import alone, so one stray
// import of image/gif, or of golang.org/x/image, anywhere in the binary
// would make it a format image.Decode accepts. This package never calls
// image.Decode, but the rule is held at the import level all the same,
// three ways: no source file under internal/ or cmd/ (tests included)
// imports another image package; conchd's dependency graph holds no other;
// and in this test binary image.DecodeConfig knows only png and jpeg.

// allowedImageImports are the image packages any file may import: the two
// decoders and the packages that decode nothing.
var allowedImageImports = map[string]bool{
	"image":       true,
	"image/color": true,
	"image/draw":  true,
	"image/png":   true,
	"image/jpeg":  true,
}

// forbiddenImageImport reports whether an import path is an image package
// other than the allowed ones.
func forbiddenImageImport(path string) bool {
	if allowedImageImports[path] {
		return false
	}
	return path == "image" || strings.HasPrefix(path, "image/") ||
		path == "golang.org/x/image" || strings.HasPrefix(path, "golang.org/x/image/")
}

func TestForbiddenImageImport(t *testing.T) {
	for path, want := range map[string]bool{
		"image": false, "image/png": false, "image/jpeg": false, "image/color": false, "image/draw": false,
		"image/gif": true, "image/color/palette": true, "golang.org/x/image/webp": true, "golang.org/x/image": true,
		"golang.org/x/imagery": false, "imageutil": false, "github.com/x/image/gif": false,
	} {
		if got := forbiddenImageImport(path); got != want {
			t.Errorf("forbiddenImageImport(%q) = %t, want %t", path, got, want)
		}
	}
}

// TestOnlyPNGAndJPEGDecodersAreImported walks every Go file under internal/
// and cmd/.
func TestOnlyPNGAndJPEGDecodersAreImported(t *testing.T) {
	root := filepath.Join("..", "..", "..")
	fset := token.NewFileSet()
	files := 0
	for _, dir := range []string{"internal", "cmd"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() || !strings.HasSuffix(path, ".go") {
				return nil
			}
			f, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
			if err != nil {
				return err
			}
			files++
			for _, imp := range f.Imports {
				p, err := strconv.Unquote(imp.Path.Value)
				if err != nil {
					return err
				}
				if forbiddenImageImport(p) {
					t.Errorf("%s imports %s: the server decodes PNG and JPEG only (docs/design/avatars.md §3.2)", path, p)
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if files < 500 {
		t.Fatalf("only %d Go files found under internal/ and cmd/: the walk is not finding the tree", files)
	}
}

// TestConchdLinksOnlyPNGAndJPEG asks the go tool for conchd's whole
// dependency graph, standard library and modules alike.
func TestConchdLinksOnlyPNGAndJPEG(t *testing.T) {
	cmd := exec.Command("go", "list", "-deps", "./cmd/conchd") // #nosec G204 -- fixed arguments
	cmd.Dir = filepath.Join("..", "..", "..")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list: %v", err)
	}
	var decoders []string
	for _, pkg := range strings.Fields(string(out)) {
		if pkg == "image/internal/imageutil" {
			continue // the decoders' own helper
		}
		if forbiddenImageImport(pkg) {
			t.Errorf("conchd links %s: the server decodes PNG and JPEG only", pkg)
		}
		if pkg == "image/png" || pkg == "image/jpeg" {
			decoders = append(decoders, pkg)
		}
	}
	if strings.Join(decoders, " ") != "image/png image/jpeg" && strings.Join(decoders, " ") != "image/jpeg image/png" {
		t.Errorf("conchd links the decoders %v, want image/png and image/jpeg", decoders)
	}
}

// In this binary, which links the server's decoders, image.DecodeConfig
// knows png and jpeg and nothing else.
func TestRegisteredFormats(t *testing.T) {
	red := avatartest.Solid(color.NRGBA{R: 255, A: 255})
	for _, c := range []struct {
		data   []byte
		format string
	}{
		{avatartest.PNG(t, avatartest.Fill(2, 2, red)), "png"},
		{avatartest.JPEG(t, avatartest.Fill(2, 2, red)), "jpeg"},
	} {
		if _, got, err := image.DecodeConfig(bytes.NewReader(c.data)); err != nil || got != c.format {
			t.Errorf("DecodeConfig = %q, %v; want %q", got, err, c.format)
		}
	}
	for _, data := range [][]byte{avatartest.GIF(), avatartest.WebP()} {
		if _, got, err := image.DecodeConfig(bytes.NewReader(data)); !errors.Is(err, image.ErrFormat) {
			t.Errorf("DecodeConfig of %q = %q, %v; want image.ErrFormat", data[:4], got, err)
		}
	}
}
