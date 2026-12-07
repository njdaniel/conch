// Package avatar turns an uploaded picture into the one rendition the server
// stores for a principal (issue #2596, docs/design/avatars.md §3.2, §3.3).
//
// Input: the raw bytes of an upload, at most schema.MaxAvatarUploadBytes,
// which the caller has already bounded. Output: a fresh PNG, square, at most
// schema.AvatarSize pixels a side, never larger than the source, with its
// dimensions. It owns the format check, the dimension caps, the JPEG EXIF
// orientation, the centre crop, the box-filter downscale and the encode. It
// owns the bounds on a decode's cost (cost.go): the scans a JPEG may hold,
// the memory a decode may take, and the time it may run. It owns no
// storage, no concurrency limit (the server's decode semaphore) and no
// policy about who may upload.
//
// Stdlib only, and only two decoders: PNG and JPEG are recognised by their
// signature and decoded by image/png and image/jpeg directly, never through
// image.Decode's registry, so a decoder some other import registers is never
// reached. The stored bytes are never the uploaded bytes: the re-encode
// writes IHDR, IDAT and IEND only, so no metadata chunk, profile, comment or
// polyglot payload survives.
package avatar

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"image/png"
	"io"

	"github.com/njdaniel/conch/pkg/schema"
)

// Format is a source format the server decodes.
type Format string

// The two formats (avatars.md §7 O3).
const (
	FormatPNG  Format = "png"
	FormatJPEG Format = "jpeg"
)

// ErrInvalid is every refusal of an upload's content: not a PNG or JPEG, a
// header that does not parse, declared dimensions over the caps, or pixels
// that do not decode (a truncated or corrupt file). The error that carries it
// says which, for the server's log; the client is told avatar_invalid.
var ErrInvalid = errors.New("avatar: not a PNG or JPEG image")

// ErrTooLarge is the dimension refusal; it is ErrInvalid too.
var ErrTooLarge error = tooLargeError{}

type tooLargeError struct{}

func (tooLargeError) Error() string {
	return fmt.Sprintf("avatar: image too large: at most %d by %d and %d pixels",
		schema.MaxAvatarSourceAxis, schema.MaxAvatarSourceAxis, schema.MaxAvatarSourcePixels)
}

func (tooLargeError) Is(target error) bool { return target == ErrInvalid }

var (
	pngSignature  = []byte("\x89PNG\r\n\x1a\n")
	jpegSignature = []byte{0xFF, 0xD8, 0xFF}
)

// Source is an upload whose format, declared dimensions and decode cost
// have been checked: what Inspect returns and Render takes. Nothing in it
// has been decoded.
type Source struct {
	data        []byte
	format      Format
	width       int
	height      int
	orientation int
	cost        int64
}

// Format is the source's format.
func (s Source) Format() Format { return s.format }

// Width and Height are the source's declared dimensions.
func (s Source) Width() int  { return s.width }
func (s Source) Height() int { return s.height }

// Cost is the estimate of Render's peak memory for the source, in bytes:
// at most MaxDecodeBytes for any source Inspect accepts.
func (s Source) Cost() int64 { return s.cost }

// Inspect identifies data's format by its content (the signature, then the
// format's own header parser), never by anything the client declared, and
// bounds what decoding it would take before a single pixel is decoded: each
// axis in [1, MaxAvatarSourceAxis] and their product at most
// MaxAvatarSourcePixels (ErrTooLarge); for a JPEG at most MaxJPEGScans scans
// and not four components; and a peak memory estimate, from the dimensions,
// the components, the subsampling, the progressive flag, a PNG's bit depth
// and interlace and the EXIF orientation, of at most MaxDecodeBytes
// (ErrTooCostly). A crafted header that claims 20000 by 20000 is refused
// here, in microseconds, whatever follows it. It reads data only, once.
func Inspect(data []byte) (Source, error) {
	var (
		format Format
		cfg    image.Config
		err    error
	)
	switch {
	case bytes.HasPrefix(data, pngSignature):
		format = FormatPNG
		cfg, err = png.DecodeConfig(bytes.NewReader(data))
	case bytes.HasPrefix(data, jpegSignature):
		format = FormatJPEG
		cfg, err = jpeg.DecodeConfig(bytes.NewReader(data))
	default:
		return Source{}, ErrInvalid
	}
	if err != nil {
		return Source{}, fmt.Errorf("%w: %s header: %w", ErrInvalid, format, err)
	}
	if !withinCaps(cfg.Width, cfg.Height) {
		return Source{}, ErrTooLarge
	}
	src := Source{data: data, format: format, width: cfg.Width, height: cfg.Height, orientation: 1}
	var decodeBytes int64
	switch format {
	case FormatJPEG:
		hd, err := walkJPEG(data)
		if err != nil {
			return Source{}, err
		}
		decodeBytes = jpegDecodeBytes(hd, cfg.Width, cfg.Height)
		src.orientation = Orientation(data)
	case FormatPNG:
		// image/png skips unknown chunks ahead of IHDR, so the fixed offsets
		// below are IHDR's only when it is the first chunk (the PNG spec
		// requires that); otherwise they would be attacker-chosen bytes and
		// the estimate could be talked down (#2603 security re-review).
		if len(data) < 33 || binary.BigEndian.Uint32(data[8:12]) != 13 || string(data[12:16]) != "IHDR" {
			return Source{}, fmt.Errorf("%w: IHDR is not the first chunk", ErrInvalid)
		}
		decodeBytes = pngDecodeBytes(data[24], data[25], data[28], cfg.Width, cfg.Height)
	}
	src.cost = decodeCost(decodeBytes, cfg.Width, cfg.Height, src.orientation)
	if src.cost > MaxDecodeBytes {
		return Source{}, fmt.Errorf("%w: about %d MiB to decode", ErrTooCostly, src.cost>>20)
	}
	return src, nil
}

// withinCaps is the dimension rule of avatars.md §3.2 step 4.
func withinCaps(w, h int) bool {
	if w < 1 || h < 1 || w > schema.MaxAvatarSourceAxis || h > schema.MaxAvatarSourceAxis {
		return false
	}
	return int64(w)*int64(h) <= schema.MaxAvatarSourcePixels
}

// ctxReader reads r in small pieces and fails once ctx has ended, so a
// decoder that keeps asking for input (a scan at a time) stops soon after
// its deadline.
type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

// ctxReadChunk bounds one read, so the context is asked often even of a
// file whose every few bytes cost a pass over the image.
const ctxReadChunk = 256

func (c ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	if len(p) > ctxReadChunk {
		p = p[:ctxReadChunk]
	}
	return c.r.Read(p)
}

// decode decodes the pixels with the format's own decoder, reading through
// ctx. A decoded image whose size is not the size its header declared is
// refused, so the caps Inspect applied are the caps of what is processed.
func (s Source) decode(ctx context.Context) (image.Image, error) {
	var (
		img image.Image
		err error
	)
	r := ctxReader{ctx: ctx, r: bytes.NewReader(s.data)}
	switch s.format {
	case FormatPNG:
		img, err = png.Decode(r)
	case FormatJPEG:
		img, err = jpeg.Decode(r)
	default:
		return nil, ErrInvalid
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		return nil, fmt.Errorf("%w: decode %s: %w", ErrInvalid, s.format, err)
	}
	if b := img.Bounds(); b.Dx() != s.width || b.Dy() != s.height {
		return nil, fmt.Errorf("%w: decoded %dx%d, header said %dx%d", ErrInvalid, b.Dx(), b.Dy(), s.width, s.height)
	}
	return img, nil
}
