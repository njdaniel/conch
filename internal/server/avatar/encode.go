package avatar

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"image/png"

	"github.com/njdaniel/conch/pkg/schema"
)

// Rendition is the one picture the server stores for a principal: a PNG,
// square, at most schema.AvatarSize a side, and its SHA-256 in lower-case
// hex, the hash the naming documents carry.
type Rendition struct {
	PNG    []byte
	SHA256 string
	Width  int
	Height int
}

// ErrTimeout is a decode stopped at MaxDecodeTime.
var ErrTimeout = errors.New("avatar: the decode took too long")

// Render decodes src and makes its rendition (avatars.md §3.3): the pixels
// are decoded (the expensive step, which the server bounds with its decode
// semaphore), a JPEG's EXIF orientation is applied, the image is cropped to
// its centred square, averaged down to min(AvatarSize, side) a side and
// encoded as a new PNG. The same source always gives the same bytes, so a
// replace with the same picture keeps its hash. A decode failure is
// ErrInvalid. The decode stops when ctx ends (ctx's error) or MaxDecodeTime
// has passed (ErrTimeout).
func Render(ctx context.Context, src Source) (Rendition, error) {
	dctx, cancel := context.WithTimeout(ctx, maxDecodeTime)
	defer cancel()
	stopped := func() error {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("avatar: render: %w", err)
		}
		if dctx.Err() != nil {
			return ErrTimeout
		}
		return nil
	}
	img, err := src.decode(dctx)
	if err := stopped(); err != nil {
		return Rendition{}, err
	}
	if err != nil {
		return Rendition{}, err
	}
	rgba := toRGBA(img)
	rgba = orient(rgba, src.orientation)
	if err := stopped(); err != nil {
		return Rendition{}, err
	}
	square := centreCrop(rgba)
	side := min(schema.AvatarSize, square.Bounds().Dx())
	out := unpremultiply(boxDownscale(square, side))
	var buf bytes.Buffer
	// The encoder writes IHDR, IDAT and IEND and nothing else for an NRGBA
	// image: no text, time, physical size, gamma or profile chunk.
	if err := png.Encode(&buf, out); err != nil {
		return Rendition{}, fmt.Errorf("avatar: encode: %w", err)
	}
	sum := sha256.Sum256(buf.Bytes())
	return Rendition{PNG: buf.Bytes(), SHA256: hex.EncodeToString(sum[:]), Width: side, Height: side}, nil
}
