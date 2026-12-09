package avatar

import (
	"encoding/binary"
	"fmt"
	"time"
)

// What a decode may cost (issue #2596's security review). The dimension
// caps bound the pixels, but not the work or the memory behind them: a
// progressive JPEG may repeat a scan tens of thousands of times inside
// 2 MiB, and a 16-bit or interlaced PNG, or a progressive JPEG's
// coefficients, take several times the bytes of the pixels. Inspect reads
// what decides both from the headers, before a pixel is decoded, and Render
// stops a decode that runs past MaxDecodeTime.

const (
	// MaxJPEGScans is the most SOS segments a JPEG may hold. A progressive
	// file has about ten; every scan is a pass over the whole image.
	MaxJPEGScans = 32
	// MaxDecodeBytes is the most memory one Render may take at its peak,
	// estimated from the headers (decodeCost): the decoder's own buffers,
	// the decoded image, the RGBA copy, the EXIF turn and the resize sums.
	// A 12-megapixel baseline photo, turned, comes under it; a 16-bit or
	// interlaced PNG or a progressive JPEG at the caps does not.
	MaxDecodeBytes = 160 << 20
	// MaxDecodeTime is how long Render may take before it stops.
	MaxDecodeTime = 10 * time.Second
)

// maxDecodeTime is MaxDecodeTime, a variable so that a test can shorten it.
var maxDecodeTime = MaxDecodeTime

// ErrTooCostly is a source whose decode would go over MaxDecodeBytes or
// MaxJPEGScans, or that is a four-component (CMYK or YCCK) JPEG. It is
// ErrInvalid too: the client is told avatar_invalid.
var ErrTooCostly error = tooCostlyError{}

type tooCostlyError struct{}

func (tooCostlyError) Error() string {
	return "avatar: image too costly to decode"
}

func (tooCostlyError) Is(target error) bool { return target == ErrInvalid }

// jpegHeader is what the marker walk learns of a JPEG.
type jpegHeader struct {
	scans       int
	sof         bool
	progressive bool
	comps       []jpegComp
	adobeRGB    bool // an Adobe APP14 segment with transform 0 (RGB)
}

type jpegComp struct {
	id, h, v int
}

// walkJPEG walks the markers of a JPEG the way image/jpeg's own loop does:
// bytes between markers (a scan's entropy-coded data, or junk) are skipped,
// as are fill bytes, a stuffed 0xFF00 and the restart markers; every other
// marker but EOI has a length. It counts the SOS segments and reads the
// first SOF and any Adobe APP14. A file that ends early ends the walk: the
// decoder refuses it later.
func walkJPEG(data []byte) (jpegHeader, error) {
	var hd jpegHeader
	i := 2
	for i < len(data) {
		if data[i] != 0xFF {
			i++
			continue
		}
		i++
		for i < len(data) && data[i] == 0xFF {
			i++
		}
		if i >= len(data) {
			break
		}
		marker := data[i]
		i++
		switch {
		case marker == 0x00, marker >= 0xD0 && marker <= 0xD7, marker == 0x01, marker == 0xD8:
			continue
		case marker == 0xD9:
			return hd, nil
		}
		if i+2 > len(data) {
			break
		}
		size := int(binary.BigEndian.Uint16(data[i:]))
		if size < 2 {
			return hd, fmt.Errorf("%w: a JPEG segment of length %d", ErrInvalid, size)
		}
		seg := data[i+2 : min(len(data), i+size)]
		i += size
		switch marker {
		case 0xDA:
			hd.scans++
			if hd.scans > MaxJPEGScans {
				return hd, fmt.Errorf("%w: more than %d scans", ErrTooCostly, MaxJPEGScans)
			}
		case 0xC0, 0xC1, 0xC2:
			if hd.sof {
				continue
			}
			hd.sof = true
			hd.progressive = marker == 0xC2
			if len(seg) < 6 {
				continue
			}
			n := int(seg[5])
			for c := 0; c < n && 6+3*c+2 < len(seg); c++ {
				f := seg[6+3*c+1]
				hd.comps = append(hd.comps, jpegComp{id: int(seg[6+3*c]), h: int(f >> 4), v: int(f & 0x0F)})
			}
			if n == 4 {
				return hd, fmt.Errorf("%w: a four-component (CMYK or YCCK) JPEG", ErrTooCostly)
			}
		case 0xEE:
			if len(seg) >= 12 && string(seg[:5]) == "Adobe" && seg[11] == 0 {
				hd.adobeRGB = true
			}
		}
	}
	return hd, nil
}

// jpegDecodeBytes is what image/jpeg allocates for hd at w by h: the
// image (padded to whole MCUs; Gray or YCbCr at its subsampling, 4:4:4
// when the ratio is not one it knows), a progressive file's coefficients
// (one 256-byte block per 8 by 8 samples of every component, all held
// until the last scan) and the RGBA copy of an RGB-coded file.
func jpegDecodeBytes(hd jpegHeader, w, h int) int64 {
	if len(hd.comps) == 1 {
		mxx, myy := int64((w+7)/8), int64((h+7)/8)
		img := mxx * myy * 64
		if hd.progressive {
			img += mxx * myy * 256
		}
		return img
	}
	if len(hd.comps) != 3 {
		return 0 // the decoder refuses it
	}
	c0 := hd.comps[0]
	if c0.h < 1 || c0.v < 1 {
		return 0
	}
	mxx, myy := int64((w+8*c0.h-1)/(8*c0.h)), int64((h+8*c0.v-1)/(8*c0.v))
	luma := 8 * int64(c0.h) * mxx * 8 * int64(c0.v) * myy
	chroma := luma // 4:4:4, and any ratio the decoder will refuse
	if c1 := hd.comps[1]; c1.h > 0 && c1.v > 0 && c0.h%c1.h == 0 && c0.v%c1.v == 0 {
		switch (c0.h/c1.h)<<4 | c0.v/c1.v {
		case 0x12, 0x21:
			chroma = luma / 2
		case 0x22, 0x41:
			chroma = luma / 4
		case 0x42:
			chroma = luma / 8
		}
	}
	total := luma + 2*chroma
	if hd.progressive {
		for _, c := range hd.comps {
			total += mxx * myy * int64(c.h) * int64(c.v) * 256
		}
	}
	ids := hd.comps[0].id == 'R' && hd.comps[1].id == 'G' && hd.comps[2].id == 'B'
	if hd.adobeRGB || ids {
		total += 4 * int64(w) * int64(h)
	}
	return total
}

// pngDecodeBytes is what image/png allocates for a w by h image of IHDR's
// bit depth, colour type and interlace: the decoded image (a grey image
// with a tRNS chunk decodes to NRGBA, so grey is counted as that), and for
// an interlaced file the seven passes as well.
func pngDecodeBytes(depth, colour, interlace byte, w, h int) int64 {
	var bpp int64
	switch colour {
	case 3: // palette
		bpp = 1
	case 0, 2, 4, 6:
		bpp = 4
		if depth == 16 {
			bpp = 8
		}
	default:
		return 0 // the decoder refuses it
	}
	n := bpp * int64(w) * int64(h)
	if interlace != 0 {
		n *= 2
	}
	return n
}

// decodeOverhead is what a render takes whatever the image's size: the
// decoders' tables and buffers, the zlib streams and the encoded PNG.
const decodeOverhead = 4 << 20

// decodeCost is the peak memory estimate of Render for a source whose
// decoder takes decodeBytes: those, the RGBA copy, the EXIF turn's copy
// when the orientation turns, the resize's sums (n columns by the square's
// side, four uint64 each) and decodeOverhead, all counted as held at once.
func decodeCost(decodeBytes int64, w, h, orientation int) int64 {
	px := int64(w) * int64(h)
	cost := decodeBytes + 4*px
	if orientation >= 2 && orientation <= 8 {
		cost += 4 * px
	}
	side := int64(min(w, h))
	cost += min(side, 256) * side * 4 * 8
	return cost + decodeOverhead
}
