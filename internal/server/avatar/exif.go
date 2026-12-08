package avatar

import (
	"encoding/binary"
	"image"
)

// The JPEG EXIF orientation reader (avatars.md §3.3, §7 O4). A phone stores
// a photo as the sensor saw it and says in one EXIF tag how to turn it; the
// browser bakes the turn into its crop before upload, and this reader does
// the same for every other client. It reads one tag, IFD0's Orientation
// (0x0112), from the first APP1 Exif segment, within the first
// exifScanLimit bytes of the file, and nothing else: every other EXIF field
// (GPS, the device, the time) is ignored here and dropped by the re-encode.

const (
	// exifScanLimit bounds how far into the file the reader looks for the
	// APP1 segment. EXIF lives right after SOI, ahead of the image data.
	exifScanLimit = 64 << 10
	// tagOrientation is the EXIF Orientation tag.
	tagOrientation = 0x0112
	// typeShort is TIFF's SHORT field type, the Orientation tag's.
	typeShort = 3
)

// Orientation is the EXIF orientation of a JPEG: 1 (as stored) to 8. Any
// file without a readable tag, a value out of range, or a PNG is 1.
func Orientation(data []byte) int {
	if len(data) > exifScanLimit {
		data = data[:exifScanLimit]
	}
	if len(data) < 4 || data[0] != 0xFF || data[1] != 0xD8 {
		return 1
	}
	i := 2
	for i+4 <= len(data) {
		if data[i] != 0xFF {
			return 1
		}
		marker := data[i+1]
		switch {
		case marker == 0xFF:
			// A fill byte before a marker.
			i++
			continue
		case marker == 0xD8 || (marker >= 0xD0 && marker <= 0xD7) || marker == 0x01:
			// Markers without a length.
			i += 2
			continue
		case marker == 0xDA || marker == 0xD9:
			// Start of scan, or the end: no EXIF ahead of the pixels.
			return 1
		}
		size := int(binary.BigEndian.Uint16(data[i+2:]))
		if size < 2 || i+2+size > len(data) {
			return 1
		}
		segment := data[i+4 : i+2+size]
		if marker == 0xE1 && len(segment) >= 6 && string(segment[:6]) == "Exif\x00\x00" {
			// The first Exif APP1 decides.
			return tiffOrientation(segment[6:])
		}
		i += 2 + size
	}
	return 1
}

// tiffOrientation reads IFD0's Orientation from a TIFF block.
func tiffOrientation(t []byte) int {
	if len(t) < 8 {
		return 1
	}
	var order binary.ByteOrder
	switch string(t[:2]) {
	case "II":
		order = binary.LittleEndian
	case "MM":
		order = binary.BigEndian
	default:
		return 1
	}
	if order.Uint16(t[2:]) != 42 {
		return 1
	}
	ifd := int64(order.Uint32(t[4:]))
	if ifd < 8 || ifd+2 > int64(len(t)) {
		return 1
	}
	n := int64(order.Uint16(t[ifd:]))
	for k := int64(0); k < n; k++ {
		e := ifd + 2 + 12*k
		if e+12 > int64(len(t)) {
			return 1
		}
		if order.Uint16(t[e:]) != tagOrientation {
			continue
		}
		if order.Uint16(t[e+2:]) != typeShort || order.Uint32(t[e+4:]) != 1 {
			return 1
		}
		v := int(order.Uint16(t[e+8:]))
		if v < 1 || v > 8 {
			return 1
		}
		return v
	}
	return 1
}

// orient applies EXIF orientation o to src, returning the image as it is to
// be shown. Orientations 5 to 8 swap the axes.
func orient(src *image.RGBA, o int) *image.RGBA {
	if o < 2 || o > 8 {
		return src
	}
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	dw, dh := w, h
	if o >= 5 {
		dw, dh = h, w
	}
	dst := image.NewRGBA(image.Rect(0, 0, dw, dh))
	for dy := 0; dy < dh; dy++ {
		for dx := 0; dx < dw; dx++ {
			var sx, sy int
			switch o {
			case 2: // mirrored horizontally
				sx, sy = w-1-dx, dy
			case 3: // turned 180 degrees
				sx, sy = w-1-dx, h-1-dy
			case 4: // mirrored vertically
				sx, sy = dx, h-1-dy
			case 5: // transposed
				sx, sy = dy, dx
			case 6: // turned 90 degrees clockwise to show
				sx, sy = dy, h-1-dx
			case 7: // transversed
				sx, sy = w-1-dy, h-1-dx
			case 8: // turned 90 degrees anticlockwise to show
				sx, sy = w-1-dy, dx
			}
			si := src.PixOffset(b.Min.X+sx, b.Min.Y+sy)
			di := dst.PixOffset(dx, dy)
			copy(dst.Pix[di:di+4], src.Pix[si:si+4])
		}
	}
	return dst
}
