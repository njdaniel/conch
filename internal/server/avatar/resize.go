package avatar

import (
	"image"
	"image/draw"
)

// toRGBA converts any decoded image to premultiplied 8-bit RGBA at the origin.
// draw.Draw knows every colour model the two decoders produce (YCbCr, CMYK,
// Gray, Gray16, NRGBA, NRGBA64, RGBA64, Paletted).
func toRGBA(img image.Image) *image.RGBA {
	b := img.Bounds()
	dst := image.NewRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	draw.Draw(dst, dst.Bounds(), img, b.Min, draw.Src)
	return dst
}

// centreCrop is the largest centred square of src, sharing its pixels. When
// the sides differ by an odd number, the extra pixel is left at the right or
// the bottom.
func centreCrop(src *image.RGBA) *image.RGBA {
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	side := min(w, h)
	x0 := b.Min.X + (w-side)/2
	y0 := b.Min.Y + (h-side)/2
	return src.SubImage(image.Rect(x0, y0, x0+side, y0+side)).(*image.RGBA)
}

// boxDownscale averages a square premultiplied image of side s down to n by n
// (n <= s), each destination pixel the area-weighted mean of the source
// pixels it covers (avatars.md §3.3). In units of 1/n of a source pixel,
// source pixel j spans [j*n, (j+1)*n) and destination pixel i spans
// [i*s, (i+1)*s), so every weight is an integer and every destination pixel's
// weights sum to s in each direction. The two passes keep their sums
// unrounded and divide once, by s*s, at the end. Averaging premultiplied
// values is what keeps a transparent pixel's colour out of its neighbours.
func boxDownscale(src *image.RGBA, n int) *image.RGBA {
	b := src.Bounds()
	s := b.Dx()
	if n >= s {
		out := image.NewRGBA(image.Rect(0, 0, s, s))
		draw.Draw(out, out.Bounds(), src, b.Min, draw.Src)
		return out
	}
	weights := boxWeights(s, n)
	// The horizontal pass: n columns by s rows, four channels, as sums.
	mid := make([]uint64, n*s*4)
	for y := 0; y < s; y++ {
		row := src.Pix[src.PixOffset(b.Min.X, b.Min.Y+y):]
		for i := 0; i < n; i++ {
			var acc [4]uint64
			for _, wt := range weights[i] {
				p := row[wt.index*4 : wt.index*4+4]
				for c := 0; c < 4; c++ {
					acc[c] += uint64(p[c]) * wt.weight
				}
			}
			copy(mid[(y*n+i)*4:], acc[:])
		}
	}
	// The vertical pass, then one rounded division.
	out := image.NewRGBA(image.Rect(0, 0, n, n))
	total := uint64(s) * uint64(s) // #nosec G115 -- s is a positive side of at most 4096 pixels
	for j := 0; j < n; j++ {
		for i := 0; i < n; i++ {
			var acc [4]uint64
			for _, wt := range weights[j] {
				p := mid[(wt.index*n+i)*4:]
				for c := 0; c < 4; c++ {
					acc[c] += p[c] * wt.weight
				}
			}
			o := out.PixOffset(i, j)
			for c := 0; c < 4; c++ {
				out.Pix[o+c] = uint8((acc[c] + total/2) / total) // #nosec G115 -- a premultiplied channel weighted by area, divided by the area: at most 255
			}
		}
	}
	// Rounding each channel on its own can leave a colour channel a step
	// above its alpha; premultiplied RGBA must not hold that.
	for o := 0; o < len(out.Pix); o += 4 {
		a := out.Pix[o+3]
		for c := 0; c < 3; c++ {
			out.Pix[o+c] = min(out.Pix[o+c], a)
		}
	}
	return out
}

// boxWeight is one source index and its share of a destination pixel.
type boxWeight struct {
	index  int
	weight uint64
}

// boxWeights lists, for each of the n destination pixels along an axis of s
// source pixels, the source pixels it overlaps and by how much.
func boxWeights(s, n int) [][]boxWeight {
	out := make([][]boxWeight, n)
	for i := 0; i < n; i++ {
		lo, hi := i*s, (i+1)*s
		for j := lo / n; j*n < hi && j < s; j++ {
			overlap := min(hi, (j+1)*n) - max(lo, j*n)
			if overlap > 0 {
				out[i] = append(out[i], boxWeight{index: j, weight: uint64(overlap)})
			}
		}
	}
	return out
}

// unpremultiply converts premultiplied RGBA to straight-alpha NRGBA, the
// model the PNG encoder writes as it is. A transparent pixel is all zero.
func unpremultiply(src *image.RGBA) *image.NRGBA {
	b := src.Bounds()
	out := image.NewNRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	for y := 0; y < b.Dy(); y++ {
		for x := 0; x < b.Dx(); x++ {
			si := src.PixOffset(b.Min.X+x, b.Min.Y+y)
			di := out.PixOffset(x, y)
			a := uint32(src.Pix[si+3])
			if a == 0 {
				continue
			}
			for c := 0; c < 3; c++ {
				out.Pix[di+c] = uint8(min(255, (uint32(src.Pix[si+c])*255+a/2)/a)) // #nosec G115 -- min(255, ...) bounds it
			}
			out.Pix[di+3] = uint8(a) // #nosec G115 -- a is an 8-bit alpha
		}
	}
	return out
}
