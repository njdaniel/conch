package avatar

import (
	"bytes"
	"compress/zlib"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"image"
	"image/color"
	"image/png"
	"runtime"
	"slices"
	"testing"

	"github.com/njdaniel/conch/internal/server/avatar/avatartest"
	"github.com/njdaniel/conch/pkg/schema"
)

var (
	red   = color.NRGBA{255, 0, 0, 255}
	green = color.NRGBA{0, 255, 0, 255}
	blue  = color.NRGBA{0, 0, 255, 255}
	white = color.NRGBA{255, 255, 255, 255}
	clear = color.NRGBA{}
)

// Inspect: format by content, dimension caps before any pixel decode.
func TestInspect(t *testing.T) {
	small := avatartest.PNG(t, avatartest.Fill(10, 10, avatartest.Solid(red)))
	smallJPEG := avatartest.JPEG(t, avatartest.Fill(10, 10, avatartest.Solid(red)))
	tests := []struct {
		name    string
		data    []byte
		format  Format
		tooBig  bool
		invalid bool
	}{
		{name: "png", data: small, format: FormatPNG},
		{name: "jpeg", data: smallJPEG, format: FormatJPEG},
		{name: "gif", data: avatartest.GIF(), invalid: true},
		{name: "webp", data: avatartest.WebP(), invalid: true},
		{name: "svg", data: avatartest.SVG(), invalid: true},
		{name: "html", data: avatartest.HTML(), invalid: true},
		{name: "empty", data: nil, invalid: true},
		{name: "a png signature and nothing else", data: small[:8], invalid: true},
		{name: "20000 by 20000", data: avatartest.PNGHeader(20000, 20000), tooBig: true},
		{name: "4097 by 1", data: avatartest.PNGHeader(4097, 1), tooBig: true},
		{name: "1 by 4097", data: avatartest.PNGHeader(1, 4097), tooBig: true},
		{name: "4000 by 3001 is over 12 million pixels", data: avatartest.PNGHeader(4000, 3001), tooBig: true},
		{name: "4096 by 2929 is under", data: avatartest.PNGHeader(4096, 2929), format: FormatPNG},
		{name: "0 by 10", data: avatartest.PNGHeader(0, 10), invalid: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			src, err := Inspect(tt.data)
			switch {
			case tt.tooBig:
				if !errors.Is(err, ErrTooLarge) || !errors.Is(err, ErrInvalid) {
					t.Fatalf("err = %v, want ErrTooLarge (which is ErrInvalid)", err)
				}
			case tt.invalid:
				if !errors.Is(err, ErrInvalid) || errors.Is(err, ErrTooLarge) {
					t.Fatalf("err = %v, want ErrInvalid alone", err)
				}
			default:
				if err != nil || src.Format() != tt.format {
					t.Fatalf("Inspect = %v, %v; want %s", src.Format(), err, tt.format)
				}
			}
		})
	}
}

// A crafted picture over the caps is refused without decoding it. The work is
// bounded, not the time: a refusal allocates nearly nothing, few times and few
// bytes. The second bomb has pixel data, so decoding it, even only to fail,
// would first allocate the image: 100 MB.
func TestInspectRefusesABombWithoutDecoding(t *testing.T) {
	header := avatartest.PNGHeader(5000, 5000)
	end := len(header) - len(avatartest.Chunk("IEND", nil))
	var pixels bytes.Buffer
	z := zlib.NewWriter(&pixels)
	if _, err := z.Write(make([]byte, 64)); err != nil {
		t.Fatal(err)
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	withPixels := slices.Concat(header[:end], avatartest.Chunk("IDAT", pixels.Bytes()), header[end:])

	for _, tt := range []struct {
		name string
		bomb []byte
	}{
		{"a header alone", avatartest.PNGHeader(20000, 20000)},
		{"with pixel data", withPixels},
	} {
		t.Run(tt.name, func(t *testing.T) {
			// One refusal first, so that a decode stops the test here
			// and is not repeated a hundred times.
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			_, err := Inspect(tt.bomb)
			runtime.ReadMemStats(&after)
			if !errors.Is(err, ErrTooLarge) {
				t.Fatalf("err = %v, want ErrTooLarge", err)
			}
			if n := after.TotalAlloc - before.TotalAlloc; n > 1<<20 {
				t.Fatalf("a refusal allocated %d bytes", n)
			}
			allocs := testing.AllocsPerRun(100, func() {
				if _, err := Inspect(tt.bomb); !errors.Is(err, ErrTooLarge) {
					t.Fatal(err)
				}
			})
			if allocs > 50 {
				t.Errorf("a refusal allocated %v times", allocs)
			}
		})
	}
}

// A truncated file passes Inspect (its header is whole) and fails Render.
func TestRenderRefusesATruncatedFile(t *testing.T) {
	gradient := func(x, y int) color.NRGBA { return color.NRGBA{uint8(x), uint8(y), uint8(x ^ y), 255} } // #nosec G115 -- a test pattern: wrapping mod 256 is intended
	for _, tt := range []struct {
		name string
		data []byte
	}{
		{"png", avatartest.PNG(t, avatartest.Fill(200, 200, gradient))},
		{"jpeg", avatartest.JPEG(t, avatartest.Fill(200, 200, gradient))},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cut := tt.data[:len(tt.data)/2]
			src, err := Inspect(cut)
			if err != nil {
				t.Fatalf("Inspect of the truncated %s: %v", tt.name, err)
			}
			if _, err := Render(context.Background(), src); !errors.Is(err, ErrInvalid) {
				t.Fatalf("Render = %v, want ErrInvalid", err)
			}
		})
	}
}

func render(t *testing.T, data []byte) (Rendition, *image.NRGBA) {
	t.Helper()
	src, err := Inspect(data)
	if err != nil {
		t.Fatal(err)
	}
	r, err := Render(context.Background(), src)
	if err != nil {
		t.Fatal(err)
	}
	if sum := sha256.Sum256(r.PNG); hex.EncodeToString(sum[:]) != r.SHA256 {
		t.Fatal("the rendition's hash is not the hash of its bytes")
	}
	img, err := png.Decode(bytes.NewReader(r.PNG))
	if err != nil {
		t.Fatal(err)
	}
	if b := img.Bounds(); b.Dx() != r.Width || b.Dy() != r.Height {
		t.Fatalf("the PNG is %v, the rendition says %dx%d", b, r.Width, r.Height)
	}
	n, ok := img.(*image.NRGBA)
	if !ok {
		out := image.NewNRGBA(img.Bounds())
		for y := 0; y < img.Bounds().Dy(); y++ {
			for x := 0; x < img.Bounds().Dx(); x++ {
				out.Set(x, y, img.At(x, y))
			}
		}
		n = out
	}
	return r, n
}

// near reports whether two colours are within tol on every channel.
func near(a, b color.NRGBA, tol int) bool {
	d := func(x, y uint8) bool { return int(x)-int(y) <= tol && int(y)-int(x) <= tol }
	return d(a.R, b.R) && d(a.G, b.G) && d(a.B, b.B) && d(a.A, b.A)
}

// The sizes served and the crop (avatars.md §3.3).
func TestRenderSizesAndCrop(t *testing.T) {
	// A 4000 by 3000 photo, red and blue at the sides the crop drops and
	// green in its centred 3000-pixel square.
	photo := avatartest.Fill(4000, 3000, func(x, _ int) color.NRGBA {
		switch {
		case x < 500:
			return red
		case x >= 3500:
			return blue
		}
		return green
	})
	tests := []struct {
		name string
		data []byte
		side int
		all  color.NRGBA
	}{
		{"a 4000 by 3000 JPEG", avatartest.JPEG(t, photo), schema.AvatarSize, green},
		{"a 100 by 100 PNG stays 100 by 100", avatartest.PNG(t, avatartest.Fill(100, 100, avatartest.Solid(blue))), 100, blue},
		{"a 300 by 100 PNG", avatartest.PNG(t, avatartest.Fill(300, 100, func(x, _ int) color.NRGBA {
			if x >= 100 && x < 200 {
				return white
			}
			return red
		})), 100, white},
		{"a 1 by 1 PNG", avatartest.PNG(t, avatartest.Fill(1, 1, avatartest.Solid(red))), 1, red},
		{"a 256 by 400 PNG", avatartest.PNG(t, avatartest.Fill(256, 400, func(_, y int) color.NRGBA {
			if y >= 72 && y < 328 {
				return green
			}
			return red
		})), 256, green},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r, img := render(t, tt.data)
			if r.Width != tt.side || r.Height != tt.side {
				t.Fatalf("rendition %dx%d, want %d square", r.Width, r.Height, tt.side)
			}
			for y := 0; y < tt.side; y++ {
				for x := 0; x < tt.side; x++ {
					if got := img.NRGBAAt(x, y); !near(got, tt.all, 3) {
						t.Fatalf("pixel (%d,%d) = %v, want %v throughout: the crop is not centred", x, y, got, tt.all)
					}
				}
			}
		})
	}
}

// A transparent source stays transparent, and a transparent pixel lends its
// colour to no neighbour.
func TestRenderKeepsTransparency(t *testing.T) {
	// 300 wide, so output column 128 straddles the edge between the
	// transparent half (columns 0 to 150, invisible red) and the blue half.
	src := avatartest.Fill(300, 300, func(x, _ int) color.NRGBA {
		if x <= 150 {
			// Invisible red: a straight-alpha average would bleed it in.
			return color.NRGBA{255, 0, 0, 0}
		}
		return blue
	})
	_, img := render(t, avatartest.PNG(t, src))
	if got := img.NRGBAAt(10, 10); got.A != 0 {
		t.Errorf("a transparent pixel came out %v", got)
	}
	if got := img.NRGBAAt(200, 10); !near(got, blue, 1) {
		t.Errorf("an opaque pixel came out %v", got)
	}
	edge := img.NRGBAAt(128, 10)
	if edge.A == 0 || edge.A == 255 || edge.R != 0 || edge.B < 250 {
		t.Errorf("the edge pixel = %v, want part-transparent blue with no red", edge)
	}
}

// Metadata is a property of the re-encode: the stored PNG's chunk list is
// IHDR [PLTE] [tRNS] IDAT* IEND, whatever the source carried.
func TestRenderStripsMetadata(t *testing.T) {
	gps := avatartest.EXIF(6, true, true)
	pic := avatartest.Fill(64, 48, func(x, y int) color.NRGBA { return color.NRGBA{uint8(x * 4), uint8(y * 5), 128, 255} }) // #nosec G115 -- a test pattern: wrapping mod 256 is intended
	tests := []struct {
		name string
		data []byte
	}{
		{"a PNG with eXIf (GPS), tEXt and iCCP", avatartest.WithPNGChunks(t, avatartest.PNG(t, pic),
			avatartest.EXIfChunk(gps), avatartest.TEXt("Comment", "taken at home"), avatartest.ICCP())},
		{"a JPEG with EXIF (GPS), a comment and an ICC profile", avatartest.WithJPEGSegments(t, avatartest.JPEG(t, pic),
			avatartest.APP1EXIF(gps), avatartest.COM("taken at home"), avatartest.APP2ICC())},
		{"a transparent PNG with tEXt", avatartest.WithPNGChunks(t, avatartest.PNG(t, avatartest.Fill(8, 8, avatartest.Solid(clear))),
			avatartest.TEXt("Author", "someone"))},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r, _ := render(t, tt.data)
			if err := CheckChunks(avatartest.ChunkTypes(t, r.PNG)); err != nil {
				t.Fatal(err)
			}
			for _, leak := range []string{"taken at home", "someone", "Exif", "ICC_PROFILE", "GPS"} {
				if bytes.Contains(r.PNG, []byte(leak)) {
					t.Errorf("the rendition holds %q", leak)
				}
			}
		})
	}
}

// CheckChunks is the allowed chunk list: IHDR, then optionally PLTE and tRNS,
// then one or more IDAT, then IEND.
func CheckChunks(types []string) error {
	i := 0
	next := func(want string) bool {
		if i < len(types) && types[i] == want {
			i++
			return true
		}
		return false
	}
	if !next("IHDR") {
		return errors.New("the PNG does not start with IHDR: " + join(types))
	}
	next("PLTE")
	next("tRNS")
	if !next("IDAT") {
		return errors.New("no IDAT after the header: " + join(types))
	}
	for next("IDAT") {
	}
	if !next("IEND") || i != len(types) {
		return errors.New("chunks other than IHDR [PLTE] [tRNS] IDAT* IEND: " + join(types))
	}
	return nil
}

func join(s []string) string {
	out := ""
	for i, v := range s {
		if i > 0 {
			out += " "
		}
		out += v
	}
	return out
}

func TestCheckChunks(t *testing.T) {
	for _, tt := range []struct {
		types []string
		ok    bool
	}{
		{[]string{"IHDR", "IDAT", "IEND"}, true},
		{[]string{"IHDR", "PLTE", "tRNS", "IDAT", "IDAT", "IEND"}, true},
		{[]string{"IHDR", "tEXt", "IDAT", "IEND"}, false},
		{[]string{"IHDR", "IDAT", "IEND", "tEXt"}, false},
		{[]string{"IHDR", "IEND"}, false},
		{[]string{"IHDR", "iCCP", "IDAT", "IEND"}, false},
	} {
		if err := CheckChunks(tt.types); (err == nil) != tt.ok {
			t.Errorf("%v: %v, want ok %t", tt.types, err, tt.ok)
		}
	}
}

// The same source always gives the same bytes: a replace with the same
// picture keeps its hash (avatars.md §3.3 O2).
func TestRenderIsDeterministic(t *testing.T) {
	data := avatartest.JPEG(t, avatartest.Fill(700, 500, func(x, y int) color.NRGBA { return color.NRGBA{uint8(x), uint8(y), uint8(x + y), 255} })) // #nosec G115 -- a test pattern: wrapping mod 256 is intended
	a, _ := render(t, data)
	b, _ := render(t, data)
	if a.SHA256 != b.SHA256 || !bytes.Equal(a.PNG, b.PNG) {
		t.Fatal("two renders of one source differ")
	}
}

// reference is an asymmetric picture: four quadrants of distinct colours,
// wider than tall, so every turn and mirror moves something.
func reference(w, h int) *image.NRGBA {
	return avatartest.Fill(w, h, func(x, y int) color.NRGBA {
		switch {
		case x < w/2 && y < h/2:
			return red
		case y < h/2:
			return green
		case x < w/2:
			return blue
		}
		return white
	})
}

// stored is what a camera stores for a picture that is shown as want once
// orientation o is applied: want with o's inverse applied.
func stored(want *image.NRGBA, o int) *image.NRGBA {
	inverse := map[int]int{1: 1, 2: 2, 3: 3, 4: 4, 5: 5, 6: 8, 7: 7, 8: 6}[o]
	rgba := toRGBA(want)
	return unpremultiply(orient(rgba, inverse))
}

// The orientation transform, exactly, over an RGBA image.
func TestOrientIsExact(t *testing.T) {
	want := reference(6, 4)
	for o := 1; o <= 8; o++ {
		got := unpremultiply(orient(toRGBA(stored(want, o)), o))
		if !got.Bounds().Eq(want.Bounds()) || !bytes.Equal(got.Pix, want.Pix) {
			t.Errorf("orientation %d does not restore the reference", o)
		}
	}
	// Orientation 6 by hand: the stored top-left pixel ends at the top right.
	src := toRGBA(avatartest.Fill(3, 2, func(x, y int) color.NRGBA {
		if x == 0 && y == 0 {
			return red
		}
		return white
	}))
	if got := orient(src, 6); got.Bounds().Dx() != 2 || got.Bounds().Dy() != 3 || got.RGBAAt(1, 0) != (color.RGBA{255, 0, 0, 255}) {
		t.Errorf("orientation 6 put the stored top-left pixel elsewhere")
	}
}

// Each of the eight EXIF orientations, carried by a JPEG, yields the same
// pixels as the unrotated reference (O4), up to JPEG's loss.
func TestRenderAppliesEXIFOrientation(t *testing.T) {
	want := reference(96, 64)
	_, ref := render(t, avatartest.PNG(t, want))
	for o := 1; o <= 8; o++ {
		for _, big := range []bool{false, true} {
			data := avatartest.WithJPEGSegments(t, avatartest.JPEG(t, stored(want, o)),
				avatartest.APP1EXIF(avatartest.EXIF(uint16(o), true, big)))
			if got := Orientation(data); got != o {
				t.Fatalf("Orientation = %d, want %d", got, o)
			}
			_, img := render(t, data)
			if !img.Bounds().Eq(ref.Bounds()) {
				t.Fatalf("orientation %d: %v, want %v", o, img.Bounds(), ref.Bounds())
			}
			// Quadrant centres, away from the edges JPEG blurs.
			for _, p := range [][2]int{{16, 16}, {48, 16}, {16, 48}, {48, 48}} {
				if g, w := img.NRGBAAt(p[0], p[1]), ref.NRGBAAt(p[0], p[1]); !near(g, w, 8) {
					t.Errorf("orientation %d (big-endian %t): pixel %v = %v, want %v", o, big, p, g, w)
				}
			}
		}
	}
}

// The reader, bytewise: every value in both byte orders, and every way the
// segment can be wrong is orientation 1.
func TestOrientation(t *testing.T) {
	base := avatartest.JPEG(t, avatartest.Fill(8, 8, avatartest.Solid(red)))
	with := func(seg ...[]byte) []byte { return avatartest.WithJPEGSegments(t, base, seg...) }
	tests := []struct {
		name string
		data []byte
		want int
	}{
		{"no EXIF", base, 1},
		{"a PNG", avatartest.PNG(t, avatartest.Fill(2, 2, avatartest.Solid(red))), 1},
		{"EXIF without the tag", with(avatartest.APP1EXIF(avatartest.EXIF(0, true, false))), 1},
		{"value 0", with(avatartest.APP1EXIF(avatartest.EXIF(0, false, true))), 1},
		{"value 9", with(avatartest.APP1EXIF(avatartest.EXIF(9, false, true))), 1},
		{"a comment first, then EXIF", with(avatartest.COM("x"), avatartest.APP1EXIF(avatartest.EXIF(3, false, false))), 3},
		{"the first Exif segment decides", with(avatartest.APP1EXIF(avatartest.EXIF(5, false, false)), avatartest.APP1EXIF(avatartest.EXIF(7, false, false))), 5},
		{"a segment that overruns the file", append(base[:2:2], 0xFF, 0xE1, 0xFF, 0xFF, 'E', 'x'), 1},
		{"a TIFF that is not", with(avatartest.APP1EXIF([]byte("XX\x00\x2a\x00\x00\x00\x08"))), 1},
		{"an IFD past the end", with(avatartest.APP1EXIF([]byte("MM\x00\x2a\x00\x00\xff\xff"))), 1},
		{"empty", nil, 1},
	}
	for o := 1; o <= 8; o++ {
		for _, big := range []bool{false, true} {
			tests = append(tests, struct {
				name string
				data []byte
				want int
			}{name: "value " + string(rune('0'+o)) + map[bool]string{true: " MM", false: " II"}[big],
				data: with(avatartest.APP1EXIF(avatartest.EXIF(uint16(o), big, big))), want: o})
		}
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := Orientation(tt.data); got != tt.want {
				t.Errorf("Orientation = %d, want %d", got, tt.want)
			}
		})
	}
	// EXIF beyond the first 64 KiB is not read.
	pad := avatartest.COM(string(bytes.Repeat([]byte{'x'}, 65530)))
	if got := Orientation(with(pad, avatartest.APP1EXIF(avatartest.EXIF(6, false, false)))); got != 1 {
		t.Errorf("an Exif segment past the scan limit was read: %d", got)
	}
}

// The box filter against known inputs.
func TestBoxDownscale(t *testing.T) {
	gray := func(vals ...uint8) *image.RGBA {
		s := 0
		for s*s < len(vals) {
			s++
		}
		img := image.NewRGBA(image.Rect(0, 0, s, s))
		for i, v := range vals {
			copy(img.Pix[i*4:], []uint8{v, v, v, 255})
		}
		return img
	}
	tests := []struct {
		name string
		src  *image.RGBA
		n    int
		want []uint8 // the red channel of each output pixel
	}{
		{"4 to 2: each output the mean of a 2 by 2 block", gray(0, 100, 200, 200, 100, 200, 200, 200, 10, 10, 50, 50, 30, 30, 50, 50), 2, []uint8{100, 200, 20, 50}},
		{"3 to 2: thirds shared", gray(0, 90, 180, 0, 90, 180, 0, 90, 180), 2, []uint8{30, 150, 30, 150}},
		{"2 to 1", gray(0, 255, 255, 0), 1, []uint8{128}},
		{"2 to 2 is a copy", gray(1, 2, 3, 4), 2, []uint8{1, 2, 3, 4}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out := boxDownscale(tt.src, tt.n)
			var got []uint8
			for i := 0; i < len(out.Pix); i += 4 {
				got = append(got, out.Pix[i])
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("got %v, want %v", got, tt.want)
			}
		})
	}
	// A sub-image (the crop) is read from its own origin.
	whole := gray(9, 9, 9, 9, 0, 255, 9, 255, 0)
	sub := whole.SubImage(image.Rect(1, 1, 3, 3)).(*image.RGBA)
	if out := boxDownscale(sub, 1); out.Pix[0] != 128 {
		t.Errorf("a sub-image's mean = %d, want 128", out.Pix[0])
	}
}
