// Package avatartest builds avatar uploads for tests (issue #2596): images
// made with the stdlib encoders, and the metadata a phone or an editor adds
// (EXIF with GPS, a tEXt comment, an ICC profile) written in by hand, so no
// binary fixture is checked in. Input: sizes, colours and the metadata to
// add. Output: the bytes of an upload, and a reader of a PNG's chunk list.
// It owns nothing at run time: only tests import it.
package avatartest

import (
	"bytes"
	"encoding/binary"
	"hash/crc32"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"testing"
)

// Fill paints an image of w by h from a colour per pixel.
func Fill(w, h int, at func(x, y int) color.NRGBA) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetNRGBA(x, y, at(x, y))
		}
	}
	return img
}

// Solid is an at function of one colour.
func Solid(c color.NRGBA) func(x, y int) color.NRGBA {
	return func(int, int) color.NRGBA { return c }
}

// PNG encodes img.
func PNG(t testing.TB, img image.Image) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// JPEG encodes img at quality 100.
func JPEG(t testing.TB, img image.Image) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 100}); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// Chunk is one PNG chunk with its CRC.
func Chunk(kind string, data []byte) []byte {
	out := make([]byte, 0, 12+len(data))
	out = binary.BigEndian.AppendUint32(out, uint32(len(data))) // #nosec G115 -- a test chunk, far below 4 GiB
	out = append(out, kind...)
	out = append(out, data...)
	crc := crc32.ChecksumIEEE(append([]byte(kind), data...))
	return binary.BigEndian.AppendUint32(out, crc)
}

// WithPNGChunks inserts chunks right after a PNG's IHDR.
func WithPNGChunks(t testing.TB, p []byte, chunks ...[]byte) []byte {
	t.Helper()
	const ihdrEnd = 8 + 8 + 13 + 4
	if len(p) < ihdrEnd || string(p[12:16]) != "IHDR" {
		t.Fatal("not a PNG with IHDR first")
	}
	out := append([]byte{}, p[:ihdrEnd]...)
	for _, c := range chunks {
		out = append(out, c...)
	}
	return append(out, p[ihdrEnd:]...)
}

// PNGHeader is a PNG of w by h that is a signature, an IHDR and an IEND and
// no pixel data at all: the header of a decompression bomb.
func PNGHeader(w, h uint32) []byte {
	ihdr := binary.BigEndian.AppendUint32(nil, w)
	ihdr = binary.BigEndian.AppendUint32(ihdr, h)
	ihdr = append(ihdr, 8, 6, 0, 0, 0) // 8-bit RGBA, no interlace
	out := []byte("\x89PNG\r\n\x1a\n")
	out = append(out, Chunk("IHDR", ihdr)...)
	return append(out, Chunk("IEND", nil)...)
}

// ChunkTypes lists a PNG's chunk types in order.
func ChunkTypes(t testing.TB, p []byte) []string {
	t.Helper()
	if !bytes.HasPrefix(p, []byte("\x89PNG\r\n\x1a\n")) {
		t.Fatal("not a PNG")
	}
	var out []string
	for i := 8; i < len(p); {
		if i+12 > len(p) {
			t.Fatalf("a truncated chunk at %d", i)
		}
		n := int(binary.BigEndian.Uint32(p[i:]))
		out = append(out, string(p[i+4:i+8]))
		i += 12 + n
	}
	return out
}

// EXIF is the TIFF block of an APP1 Exif segment (or a PNG eXIf chunk): IFD0
// with the Orientation tag, when orientation is not 0, and, with gps, a GPS
// IFD holding a latitude reference and a latitude, the fields that place a
// photo. big picks the byte order (MM against II).
func EXIF(orientation uint16, gps, big bool) []byte {
	var order binary.AppendByteOrder = binary.LittleEndian
	head := []byte("II")
	if big {
		order, head = binary.BigEndian, []byte("MM")
	}
	b := append([]byte{}, head...)
	b = order.AppendUint16(b, 42)
	b = order.AppendUint32(b, 8)
	var entries [][]byte
	entry := func(tag, typ uint16, count, value uint32, short bool) []byte {
		e := order.AppendUint16(nil, tag)
		e = order.AppendUint16(e, typ)
		e = order.AppendUint32(e, count)
		if short {
			e = order.AppendUint16(e, uint16(value)) // #nosec G115 -- an EXIF SHORT value the test chose
			return append(e, 0, 0)
		}
		return order.AppendUint32(e, value)
	}
	if orientation != 0 {
		entries = append(entries, entry(0x0112, 3, 1, uint32(orientation), true))
	}
	n := len(entries)
	if gps {
		n++
	}
	ifd0End := 8 + 2 + 12*n + 4
	if gps {
		entries = append(entries, entry(0x8825, 4, 1, uint32(ifd0End), false)) // #nosec G115 -- an offset inside a test EXIF block of a few dozen bytes
	}
	b = order.AppendUint16(b, uint16(len(entries))) // #nosec G115 -- a handful of test entries
	for _, e := range entries {
		b = append(b, e...)
	}
	b = order.AppendUint32(b, 0)
	if gps {
		// GPSLatitudeRef "N" and GPSLatitude as three rationals after the IFD.
		ratOffset := ifd0End + 2 + 2*12 + 4
		b = order.AppendUint16(b, 2)
		b = append(b, entry(0x0001, 2, 2, 0, false)...)
		copy(b[len(b)-4:], "N\x00\x00\x00")
		b = append(b, entry(0x0002, 5, 3, uint32(ratOffset), false)...) // #nosec G115 -- an offset inside a test EXIF block of a few dozen bytes
		b = order.AppendUint32(b, 0)
		for _, v := range []uint32{51, 1, 30, 1, 2600, 100} {
			b = order.AppendUint32(b, v)
		}
	}
	return b
}

// jpegSegment is a JPEG marker segment carrying data.
func jpegSegment(marker byte, data []byte) []byte {
	out := []byte{0xFF, marker}
	out = binary.BigEndian.AppendUint16(out, uint16(len(data)+2)) // #nosec G115 -- a test segment the caller keeps under 64 KiB
	return append(out, data...)
}

// WithJPEGSegments inserts segments right after a JPEG's SOI.
func WithJPEGSegments(t testing.TB, j []byte, segments ...[]byte) []byte {
	t.Helper()
	if len(j) < 2 || j[0] != 0xFF || j[1] != 0xD8 {
		t.Fatal("not a JPEG")
	}
	out := append([]byte{}, j[:2]...)
	for _, s := range segments {
		out = append(out, s...)
	}
	return append(out, j[2:]...)
}

// APP1EXIF is an APP1 Exif segment holding tiff.
func APP1EXIF(tiff []byte) []byte {
	return jpegSegment(0xE1, append([]byte("Exif\x00\x00"), tiff...))
}

// APP2ICC is an APP2 ICC_PROFILE segment, a one-part profile of junk bytes.
func APP2ICC() []byte {
	data := append([]byte("ICC_PROFILE\x00"), 1, 1)
	return jpegSegment(0xE2, append(data, bytes.Repeat([]byte{0x42}, 128)...))
}

// COM is a JPEG comment segment.
func COM(text string) []byte { return jpegSegment(0xFE, []byte(text)) }

// TEXt is a PNG tEXt chunk.
func TEXt(key, value string) []byte {
	return Chunk("tEXt", append(append([]byte(key), 0), value...))
}

// ICCP is a PNG iCCP chunk: a name and a (junk) deflated profile.
func ICCP() []byte {
	return Chunk("iCCP", append([]byte("junk\x00\x00"), 0x78, 0x9c, 0x03, 0x00, 0x00, 0x00, 0x00, 0x01))
}

// EXIfChunk is a PNG eXIf chunk holding tiff.
func EXIfChunk(tiff []byte) []byte { return Chunk("eXIf", tiff) }

// GIF is a valid one-pixel GIF89a, written by hand (the server links no GIF
// decoder, and neither may its tests).
func GIF() []byte {
	return []byte("GIF89a\x01\x00\x01\x00\x80\x00\x00\xff\x00\x00\x00\x00\x00" +
		"!\xf9\x04\x00\x00\x00\x00\x00,\x00\x00\x00\x00\x01\x00\x01\x00\x00\x02\x02D\x01\x00;")
}

// WebP is the head of a lossy WebP: RIFF, WEBP, VP8.
func WebP() []byte {
	return []byte("RIFF\x24\x00\x00\x00WEBPVP8 \x18\x00\x00\x00\x30\x01\x00\x9d\x01\x2a\x01\x00\x01\x00\x02\x00\x34\x25\xa4\x00\x03\x70\x00\xfe\xfb\x94\x00\x00")
}

// SVG is a small SVG with a script.
func SVG() []byte {
	return []byte(`<svg xmlns="http://www.w3.org/2000/svg" width="10" height="10"><script>alert(1)</script></svg>`)
}

// HTML is a small HTML document.
func HTML() []byte {
	return []byte("<!doctype html><html><body><script>alert(1)</script></body></html>")
}

// Oriented is img as EXIF orientation o (1 to 8) says to show it: the
// mapping of the EXIF specification, written out here on its own so that a
// test does not check the server's transform against itself.
func Oriented(img *image.NRGBA, o int) *image.NRGBA {
	w, h := img.Bounds().Dx(), img.Bounds().Dy()
	dw, dh := w, h
	if o >= 5 && o <= 8 {
		dw, dh = h, w
	}
	out := image.NewNRGBA(image.Rect(0, 0, dw, dh))
	for y := 0; y < dh; y++ {
		for x := 0; x < dw; x++ {
			sx, sy := x, y
			switch o {
			case 2:
				sx = w - 1 - x
			case 3:
				sx, sy = w-1-x, h-1-y
			case 4:
				sy = h - 1 - y
			case 5:
				sx, sy = y, x
			case 6:
				sx, sy = y, h-1-x
			case 7:
				sx, sy = w-1-y, h-1-x
			case 8:
				sx, sy = w-1-y, x
			}
			out.SetNRGBA(x, y, img.NRGBAAt(img.Bounds().Min.X+sx, img.Bounds().Min.Y+sy))
		}
	}
	return out
}

// Stored is what a camera stores for a picture shown as want once
// orientation o is applied: want under o's inverse (6 and 8 are each
// other's; every other orientation is its own).
func Stored(want *image.NRGBA, o int) *image.NRGBA {
	switch o {
	case 6:
		o = 8
	case 8:
		o = 6
	}
	return Oriented(want, o)
}

// PNGHeaderOf is PNGHeader with IHDR's bit depth, colour type and
// interlace method given.
func PNGHeaderOf(w, h uint32, depth, colour, interlace byte) []byte {
	ihdr := binary.BigEndian.AppendUint32(nil, w)
	ihdr = binary.BigEndian.AppendUint32(ihdr, h)
	ihdr = append(ihdr, depth, colour, 0, 0, interlace)
	out := []byte("\x89PNG\r\n\x1a\n")
	out = append(out, Chunk("IHDR", ihdr)...)
	if colour == 3 {
		out = append(out, Chunk("PLTE", []byte{0, 0, 0})...)
		out = append(out, Chunk("IDAT", nil)...)
	}
	return append(out, Chunk("IEND", nil)...)
}

// JPEGComponent is one component of a JPEGHeader: its id and its
// horizontal and vertical sampling factors.
type JPEGComponent struct {
	ID, H, V byte
}

// JPEGHeader is a JPEG of w by h that is SOI, a SOF (SOF2 when progressive,
// SOF0 otherwise) with the components given, any segments given after it,
// an SOS header and EOI: enough for a header parser, and no pixel data.
func JPEGHeader(w, h uint16, progressive bool, comps []JPEGComponent, segments ...[]byte) []byte {
	sof := []byte{8}
	sof = binary.BigEndian.AppendUint16(sof, h)
	sof = binary.BigEndian.AppendUint16(sof, w)
	sof = append(sof, byte(len(comps))) // #nosec G115 -- a test's handful of components
	for _, c := range comps {
		sof = append(sof, c.ID, c.H<<4|c.V, 0)
	}
	marker := byte(0xC0)
	if progressive {
		marker = 0xC2
	}
	out := append([]byte{0xFF, 0xD8}, jpegSegment(marker, sof)...)
	for _, s := range segments {
		out = append(out, s...)
	}
	out = append(out, jpegSegment(0xDA, []byte{1, comps[0].ID, 0, 0, 0x3F, 0})...)
	return append(out, 0xFF, 0xD9)
}

// Segment is a JPEG segment of the marker given.
func Segment(marker byte, data []byte) []byte { return jpegSegment(marker, data) }

// ScanBomb is a progressive greyscale JPEG of w by h whose first scan is the
// DC scan and which then repeats an AC scan that is all end-of-band runs n
// times: every repeat is a pass over every block of the image in a few
// dozen bytes (the security review of issue #2596).
func ScanBomb(w, h, n int) []byte {
	var b bytes.Buffer
	b.Write([]byte{0xFF, 0xD8})
	// DQT table 0, all ones.
	b.Write([]byte{0xFF, 0xDB, 0x00, 0x43, 0x00})
	b.Write(bytes.Repeat([]byte{1}, 64))
	// SOF2, one component.
	b.Write([]byte{0xFF, 0xC2, 0x00, 0x0B, 0x08})
	b.Write(binary.BigEndian.AppendUint16(nil, uint16(h))) // #nosec G115 -- a test size under 65536
	b.Write(binary.BigEndian.AppendUint16(nil, uint16(w))) // #nosec G115 -- a test size under 65536
	b.Write([]byte{0x01, 0x01, 0x11, 0x00})
	// Two Huffman tables of one one-bit code: DC difference 0, and AC
	// symbol 0xE0, an end-of-band run of 2^14 blocks.
	dht := func(class, sym byte) {
		b.Write([]byte{0xFF, 0xC4, 0x00, 0x14, class << 4, 1})
		b.Write(make([]byte, 15))
		b.WriteByte(sym)
	}
	dht(0, 0x00)
	dht(1, 0xE0)
	blocks := ((w + 7) / 8) * ((h + 7) / 8)
	b.Write([]byte{0xFF, 0xDA, 0x00, 0x08, 0x01, 0x01, 0x00, 0x00, 0x00, 0x00})
	b.Write(make([]byte, (blocks+7)/8))
	syms := (blocks + 16383) / 16384
	ac := append([]byte{0xFF, 0xDA, 0x00, 0x08, 0x01, 0x01, 0x00, 0x01, 0x3F, 0x00}, make([]byte, (syms*15+7)/8)...)
	for range n {
		b.Write(ac)
	}
	b.Write([]byte{0xFF, 0xD9})
	return b.Bytes()
}
