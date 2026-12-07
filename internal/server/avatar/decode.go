// Package avatar turns an uploaded picture into the one rendition the server
// stores for a principal (issue #2596, docs/design/avatars.md §3.2, §3.3).
//
// Input: the raw bytes of an upload, at most schema.MaxAvatarUploadBytes,
// which the caller has already bounded. Output: a fresh PNG, square, at most
// schema.AvatarSize pixels a side, never larger than the source, with its
// dimensions. It owns the format check, the dimension caps, the JPEG EXIF
// orientation, the centre crop, the box-filter downscale and the encode. It
// owns no storage, no concurrency limit (the server's decode semaphore) and
// no policy about who may upload.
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
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"image/png"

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

// Source is an upload whose format and declared dimensions have been checked:
// what Inspect returns and Render takes. Nothing in it has been decoded.
type Source struct {
	data   []byte
	format Format
	width  int
	height int
}

// Format is the source's format.
func (s Source) Format() Format { return s.format }

// Width and Height are the source's declared dimensions.
func (s Source) Width() int  { return s.width }
func (s Source) Height() int { return s.height }

// Inspect identifies data's format by its content (the signature, then the
// format's own header parser), never by anything the client declared, and
// bounds the declared dimensions before a single pixel is decoded: each axis
// in [1, MaxAvatarSourceAxis] and their product at most
// MaxAvatarSourcePixels. A crafted header that claims 20000 by 20000 is
// refused here, in microseconds, whatever follows it. It reads data only; it
// is cheap enough to run before the decode semaphore is taken.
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
	return Source{data: data, format: format, width: cfg.Width, height: cfg.Height}, nil
}

// withinCaps is the dimension rule of avatars.md §3.2 step 4.
func withinCaps(w, h int) bool {
	if w < 1 || h < 1 || w > schema.MaxAvatarSourceAxis || h > schema.MaxAvatarSourceAxis {
		return false
	}
	return int64(w)*int64(h) <= schema.MaxAvatarSourcePixels
}

// decode decodes the pixels with the format's own decoder. A decoded image
// whose size is not the size its header declared is refused, so the caps
// Inspect applied are the caps of what is processed.
func (s Source) decode() (image.Image, error) {
	var (
		img image.Image
		err error
	)
	switch s.format {
	case FormatPNG:
		img, err = png.Decode(bytes.NewReader(s.data))
	case FormatJPEG:
		img, err = jpeg.Decode(bytes.NewReader(s.data))
	default:
		return nil, ErrInvalid
	}
	if err != nil {
		return nil, fmt.Errorf("%w: decode %s: %w", ErrInvalid, s.format, err)
	}
	if b := img.Bounds(); b.Dx() != s.width || b.Dy() != s.height {
		return nil, fmt.Errorf("%w: decoded %dx%d, header said %dx%d", ErrInvalid, b.Dx(), b.Dy(), s.width, s.height)
	}
	return img, nil
}
