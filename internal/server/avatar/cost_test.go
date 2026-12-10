package avatar

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"strings"
	"testing"
	"time"

	"github.com/njdaniel/conch/internal/server/avatar/avatartest"
	"github.com/njdaniel/conch/pkg/schema"
)

// The scan bomb of the security review: a 4000 by 3000 progressive JPEG
// whose AC scan is repeated until the file fills the upload cap took 2m50s
// to render. Inspect now refuses any file with more than MaxJPEGScans scans,
// before a pixel is decoded.
func TestInspectRefusesAScanBomb(t *testing.T) {
	base := len(avatartest.ScanBomb(4000, 3000, 0))
	scan := len(avatartest.ScanBomb(4000, 3000, 1)) - base
	full := (schema.MaxAvatarUploadBytes - base) / scan
	tests := []struct {
		name  string
		scans int // AC scans; the file holds one more, the DC scan
		ok    bool
	}{
		{"the DC scan and 31 AC scans: 32", MaxJPEGScans - 1, true},
		{"33 scans", MaxJPEGScans, false},
		{"as many scans as fit in 2 MiB", full, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			data := avatartest.ScanBomb(4000, 3000, tt.scans)
			if len(data) > schema.MaxAvatarUploadBytes {
				t.Fatalf("the bomb is %d bytes, over the cap", len(data))
			}
			src, err := Inspect(data)
			if tt.ok {
				if err != nil {
					t.Fatalf("Inspect: %v", err)
				}
				// At the scan limit, the source still fits the decode memory budget.
				if cost := src.Cost(); cost <= 0 || cost > MaxDecodeBytes {
					t.Errorf("Inspect estimated %d bytes, want a positive cost within %d bytes", cost, MaxDecodeBytes)
				}
				// It still renders. The bound only catches a hang (the bomb
				// itself took minutes); CI runners vary too much for a tight one.
				start := time.Now()
				if _, err := Render(context.Background(), src); err != nil {
					t.Fatalf("Render: %v", err)
				}
				if d := time.Since(start); d > time.Minute {
					t.Errorf("32 scans took %s to render", d)
				}
				return
			}
			if !errors.Is(err, ErrTooCostly) || !errors.Is(err, ErrInvalid) {
				t.Fatalf("Inspect = %v, want ErrTooCostly and ErrInvalid", err)
			}
			if reason := fmt.Sprintf("more than %d scans", MaxJPEGScans); !strings.Contains(err.Error(), reason) {
				t.Errorf("Inspect = %v, want refusal reason %q", err, reason)
			}
		})
	}
}

// Render stops a decode when its time is up or its caller's context ends.
func TestRenderStops(t *testing.T) {
	src, err := Inspect(avatartest.ScanBomb(4000, 3000, MaxJPEGScans-1))
	if err != nil {
		t.Fatal(err)
	}
	t.Run("at the deadline", func(t *testing.T) {
		maxDecodeTime = time.Millisecond
		t.Cleanup(func() { maxDecodeTime = MaxDecodeTime })
		start := time.Now()
		_, err := Render(context.Background(), src)
		if !errors.Is(err, ErrTimeout) {
			t.Fatalf("Render = %v, want ErrTimeout", err)
		}
		if d := time.Since(start); d > time.Second {
			t.Errorf("stopping took %s", d)
		}
	})
	t.Run("when the caller goes", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if _, err := Render(ctx, src); !errors.Is(err, context.Canceled) || errors.Is(err, ErrTimeout) {
			t.Fatalf("Render = %v, want context.Canceled", err)
		}
	})
}

// The memory budget (the security review's table, made here): each source
// is refused, or its estimate comes under MaxDecodeBytes. The estimates are
// upper bounds; the peaks measured for the accepted 4000 by 3000 baseline
// photo were about 97 MiB as stored and 142 MiB turned by EXIF (whole process RSS).
func TestInspectBoundsDecodeMemory(t *testing.T) {
	y := func(id, h, v byte) avatartest.JPEGComponent { return avatartest.JPEGComponent{ID: id, H: h, V: v} }
	ycc := func(h, v byte) []avatartest.JPEGComponent {
		return []avatartest.JPEGComponent{y(1, h, v), y(2, 1, 1), y(3, 1, 1)}
	}
	turned := avatartest.APP1EXIF(avatartest.EXIF(6, false, true))
	adobeRGB := avatartest.Segment(0xEE, []byte("Adobe\x00\x64\x00\x00\x00\x00\x00"))
	tests := []struct {
		name string
		data []byte
		// want is the refusal, or nil for an accepted source; min is the
		// least its estimate may be, a floor that keeps the estimate honest.
		want error
		min  int64
	}{
		{"baseline 4:2:0, 4000x3000", avatartest.JPEGHeader(4000, 3000, false, ycc(2, 2)), nil, 4000 * 3000 * 5.5},
		{"baseline 4:2:0, turned", avatartest.JPEGHeader(4000, 3000, false, ycc(2, 2), turned), nil, 4000 * 3000 * 9.5},
		{"baseline 4:4:4, turned", avatartest.JPEGHeader(4000, 3000, false, ycc(1, 1), turned), nil, 4000 * 3000 * 11},
		{"baseline greyscale", avatartest.JPEGHeader(4000, 3000, false, []avatartest.JPEGComponent{y(1, 1, 1)}), nil, 4000 * 3000 * 5},
		{"progressive 4:4:4 at the caps", avatartest.JPEGHeader(4000, 3000, true, ycc(1, 1)), ErrTooCostly, 0},
		{"progressive 4:4:4, turned", avatartest.JPEGHeader(4000, 3000, true, ycc(1, 1), turned), ErrTooCostly, 0},
		{"progressive 4:2:0, 2000x1500", avatartest.JPEGHeader(2000, 1500, true, ycc(2, 2)), nil, 2000 * 1500 * 11.5},
		{"baseline RGB (Adobe transform 0), turned", avatartest.JPEGHeader(4000, 3000, false, ycc(1, 1), adobeRGB, turned), ErrTooCostly, 0},
		{"CMYK", avatartest.JPEGHeader(100, 100, false, []avatartest.JPEGComponent{y(1, 1, 1), y(2, 1, 1), y(3, 1, 1), y(4, 1, 1)}), ErrTooCostly, 0},
		{"progressive CMYK", avatartest.JPEGHeader(4000, 3000, true, []avatartest.JPEGComponent{y(1, 1, 1), y(2, 1, 1), y(3, 1, 1), y(4, 1, 1)}), ErrTooCostly, 0},
		{"PNG 8-bit RGBA, 4000x3000", avatartest.PNGHeaderOf(4000, 3000, 8, 6, 0), nil, 4000 * 3000 * 8},
		{"PNG 8-bit RGBA, interlaced", avatartest.PNGHeaderOf(4000, 3000, 8, 6, 1), ErrTooCostly, 0},
		{"PNG 16-bit RGBA", avatartest.PNGHeaderOf(4000, 3000, 16, 6, 0), ErrTooCostly, 0},
		{"PNG 16-bit RGBA, interlaced", avatartest.PNGHeaderOf(4000, 3000, 16, 6, 1), ErrTooCostly, 0},
		{"PNG 16-bit grey, 3000x3000", avatartest.PNGHeaderOf(3000, 3000, 16, 0, 0), nil, 3000 * 3000 * 12},
		{"PNG palette, 4000x3000", avatartest.PNGHeaderOf(4000, 3000, 8, 3, 0), nil, 4000 * 3000 * 5},
		// An unknown chunk ahead of IHDR puts "8-bit palette, not interlaced"
		// at IHDR's usual offsets while the real header says 16-bit
		// interlaced RGBA; image/png would accept it (#2603 re-review).
		{"PNG with a chunk ahead of IHDR", ihdrNotFirst(avatartest.PNGHeaderOf(4096, 2929, 16, 6, 1)), ErrInvalid, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			src, err := Inspect(tt.data)
			if tt.want != nil {
				if !errors.Is(err, tt.want) || !errors.Is(err, ErrInvalid) {
					t.Fatalf("Inspect = %v, want %v", err, tt.want)
				}
				return
			}
			if err != nil {
				t.Fatalf("Inspect: %v", err)
			}
			if src.Cost() > MaxDecodeBytes || src.Cost() < tt.min {
				t.Errorf("estimate %d MiB, want between %d MiB and the budget", src.Cost()>>20, tt.min>>20)
			}
		})
	}
}

// The estimate is not below everything a render of a real file allocates
// (the stdlib encoders' output, decoded and rendered): the total allocated
// is more than the peak held, so this is a strict check.
func TestCostCoversAllocations(t *testing.T) {
	img := image.NewYCbCr(image.Rect(0, 0, 1600, 1200), image.YCbCrSubsampleRatio420)
	for i := range img.Y {
		img.Y[i] = byte(i)
	}
	var b bytes.Buffer
	if err := jpeg.Encode(&b, img, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatal(err)
	}
	photo := avatartest.WithJPEGSegments(t, b.Bytes(), avatartest.APP1EXIF(avatartest.EXIF(6, false, false)))
	rgba := avatartest.PNG(t, avatartest.Fill(1600, 1200, avatartest.Solid(color.NRGBA{R: 9, A: 200})))
	for name, data := range map[string][]byte{"a turned JPEG": photo, "an RGBA PNG": rgba} {
		src, err := Inspect(data)
		if err != nil {
			t.Fatal(err)
		}
		allocs := testing.Benchmark(func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if _, err := Render(context.Background(), src); err != nil {
					b.Fatal(err)
				}
			}
		}).AllocedBytesPerOp()
		if allocs > src.Cost() {
			t.Errorf("%s: rendering allocates %d bytes, the estimate is %d", name, allocs, src.Cost())
		}
	}
}

// ihdrNotFirst splices a 13-byte unknown chunk between the signature and
// IHDR whose bytes, read at IHDR's fixed offsets, say 8-bit palette and no
// interlace.
func ihdrNotFirst(p []byte) []byte {
	decoy := make([]byte, 13)
	decoy[8], decoy[9], decoy[12] = 8, 3, 0
	out := append([]byte{}, p[:8]...)
	out = append(out, avatartest.Chunk("zzZz", decoy)...)
	return append(out, p[8:]...)
}
