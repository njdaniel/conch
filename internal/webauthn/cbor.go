package webauthn

import (
	"encoding/binary"
	"math"
	"unicode/utf8"
)

// The CBOR subset (RFC 8949) this package reads (design §8.3, condition 1).
// Anything outside it is a refusal:
//
//   - definite lengths only, and only major types 0 to 5 (unsigned and
//     negative integers, byte and text strings, arrays, maps) and 7 for the
//     simple values false, true and null; no tags, floats, undefined or other
//     simple values;
//   - every head (integer value, length or count) in its shortest form;
//   - text strings valid UTF-8; map keys integers or text, never repeated;
//   - an item nested inside four containers (depth 5) is refused: the
//     top-level item is depth 1;
//   - a whole input of at most maxInput bytes;
//   - nothing allocated by declared size: a length or count is checked
//     against the bytes left before anything is made, and string items are
//     sub-slices of the input.
//
// Because every head is minimal and keys are kept in input order, an
// accepted input re-encodes (encodeCBOR) to exactly the bytes read.

const (
	maxInput     = 16 << 10 // bytes in any one input: CBOR, client data, authenticator data
	maxCBORDepth = 4
)

type cborType uint8

const (
	cborInvalid cborType = iota // the zero item: what a missing map entry reads as
	cborUint                    // n is the value
	cborNeg                     // the value is -1 - n
	cborBytes
	cborText
	cborArray
	cborMap
	cborFalse
	cborTrue
	cborNull
)

type cborItem struct {
	typ cborType
	n   uint64     // cborUint, cborNeg: the argument
	b   []byte     // cborBytes, cborText: a sub-slice of the input
	arr []cborItem // cborArray
	kvs []cborPair // cborMap, in input order
}

type cborPair struct {
	k, v cborItem
}

// int returns an integer item's value as an int64, and false for any other
// item or one outside int64's range.
func (it cborItem) int() (int64, bool) {
	switch it.typ {
	case cborUint:
		if it.n > math.MaxInt64 {
			return 0, false
		}
		return int64(it.n), true
	case cborNeg:
		if it.n > math.MaxInt64 {
			return 0, false
		}
		return -1 - int64(it.n), true
	}
	return 0, false
}

// decodeCBOR reads exactly one item that fills the whole input.
func decodeCBOR(data []byte) (cborItem, error) {
	it, n, err := decodeCBORPrefix(data)
	if err != nil {
		return cborItem{}, err
	}
	if n != len(data) {
		return cborItem{}, refuse(checkCBORTrailing)
	}
	return it, nil
}

// decodeCBORPrefix reads the one item at the start of data and returns it
// with the number of bytes it took. Bytes after it are the caller's.
func decodeCBORPrefix(data []byte) (cborItem, int, error) {
	if len(data) > maxInput {
		return cborItem{}, 0, refuse(checkCBORSize)
	}
	d := cborDecoder{data: data}
	it, err := d.item(1)
	if err != nil {
		return cborItem{}, 0, err
	}
	return it, d.off, nil
}

type cborDecoder struct {
	data []byte
	off  int
}

func (d *cborDecoder) left() uint64 { return uint64(len(d.data) - d.off) } //nolint:gosec // d.off <= len(d.data) always

// head reads an item's initial byte and argument. Indefinite lengths,
// reserved additional information and non-minimal arguments are refused
// here; major type 7 is the caller's.
func (d *cborDecoder) head() (major byte, ai byte, arg uint64, err error) {
	if d.off >= len(d.data) {
		return 0, 0, 0, refuse(checkCBORTruncated)
	}
	ib := d.data[d.off]
	d.off++
	major, ai = ib>>5, ib&0x1f
	if major == 7 {
		return major, ai, 0, nil
	}
	var size int
	switch {
	case ai < 24:
		return major, ai, uint64(ai), nil
	case ai == 24:
		size = 1
	case ai == 25:
		size = 2
	case ai == 26:
		size = 4
	case ai == 27:
		size = 8
	case ai == 31:
		return 0, 0, 0, refuse(checkCBORIndefinite)
	default: // 28, 29, 30
		return 0, 0, 0, refuse(checkCBORReserved)
	}
	if len(d.data)-d.off < size {
		return 0, 0, 0, refuse(checkCBORTruncated)
	}
	b := d.data[d.off : d.off+size]
	d.off += size
	var minimum uint64 // the smallest value that needs this size
	switch size {
	case 1:
		arg, minimum = uint64(b[0]), 24
	case 2:
		arg, minimum = uint64(binary.BigEndian.Uint16(b)), 1<<8
	case 4:
		arg, minimum = uint64(binary.BigEndian.Uint32(b)), 1<<16
	case 8:
		arg, minimum = binary.BigEndian.Uint64(b), 1<<32
	}
	if arg < minimum {
		return 0, 0, 0, refuse(checkCBORNonMinimal)
	}
	return major, ai, arg, nil
}

func (d *cborDecoder) item(depth int) (cborItem, error) {
	if depth > maxCBORDepth {
		return cborItem{}, refuse(checkCBORDepth)
	}
	major, ai, arg, err := d.head()
	if err != nil {
		return cborItem{}, err
	}
	switch major {
	case 0:
		return cborItem{typ: cborUint, n: arg}, nil
	case 1:
		return cborItem{typ: cborNeg, n: arg}, nil
	case 2, 3:
		if arg > d.left() {
			return cborItem{}, refuse(checkCBORTruncated)
		}
		end := d.off + int(arg) //nolint:gosec // arg <= len(d.data) - d.off, checked above
		b := d.data[d.off:end:end]
		d.off = end
		if major == 2 {
			return cborItem{typ: cborBytes, b: b}, nil
		}
		if !utf8.Valid(b) {
			return cborItem{}, refuse(checkCBORUTF8)
		}
		return cborItem{typ: cborText, b: b}, nil
	case 4:
		// Each element takes at least one byte, so a count above the bytes
		// left cannot be honest; nothing is made from it.
		if arg > d.left() {
			return cborItem{}, refuse(checkCBORTruncated)
		}
		var arr []cborItem
		for range arg {
			el, err := d.item(depth + 1)
			if err != nil {
				return cborItem{}, err
			}
			arr = append(arr, el)
		}
		return cborItem{typ: cborArray, arr: arr}, nil
	case 5:
		if arg > d.left()/2 {
			return cborItem{}, refuse(checkCBORTruncated)
		}
		var kvs []cborPair
		// Each key's encoded bytes, to refuse a repeat: heads are minimal,
		// so two keys are equal exactly when their encodings are. A short
		// list for the maps WebAuthn uses; a set once a map is larger, so a
		// 16 KiB map of thousands of keys costs linear time, not quadratic.
		var keys []string
		var seen map[string]struct{}
		if arg > 16 {
			seen = make(map[string]struct{}) // grows with keys read, never by the declared count
		}
		for range arg {
			start := d.off
			k, err := d.item(depth + 1)
			if err != nil {
				return cborItem{}, err
			}
			if k.typ != cborUint && k.typ != cborNeg && k.typ != cborText {
				return cborItem{}, refuse(checkCBORKeyType)
			}
			enc := string(d.data[start:d.off])
			if seen != nil {
				if _, dup := seen[enc]; dup {
					return cborItem{}, refuse(checkCBORDuplicate)
				}
				seen[enc] = struct{}{}
			} else {
				for _, prev := range keys {
					if prev == enc {
						return cborItem{}, refuse(checkCBORDuplicate)
					}
				}
				keys = append(keys, enc)
			}
			v, err := d.item(depth + 1)
			if err != nil {
				return cborItem{}, err
			}
			kvs = append(kvs, cborPair{k: k, v: v})
		}
		return cborItem{typ: cborMap, kvs: kvs}, nil
	case 6:
		return cborItem{}, refuse(checkCBORTag)
	default: // 7
		switch ai {
		case 20:
			return cborItem{typ: cborFalse}, nil
		case 21:
			return cborItem{typ: cborTrue}, nil
		case 22:
			return cborItem{typ: cborNull}, nil
		case 31:
			return cborItem{}, refuse(checkCBORIndefinite) // a stray break
		default: // 23 undefined, 24 simple, 25 to 27 floats, other simple values
			return cborItem{}, refuse(checkCBORSimple)
		}
	}
}

// encodeCBOR writes an item with minimal heads, keys in the order held.
// For an item decodeCBOR accepted it gives back exactly the input.
func encodeCBOR(it cborItem) []byte {
	return appendCBOR(nil, it)
}

func appendCBOR(out []byte, it cborItem) []byte {
	switch it.typ {
	case cborUint:
		return appendHead(out, 0, it.n)
	case cborNeg:
		return appendHead(out, 1, it.n)
	case cborBytes:
		return append(appendHead(out, 2, uint64(len(it.b))), it.b...)
	case cborText:
		return append(appendHead(out, 3, uint64(len(it.b))), it.b...)
	case cborArray:
		out = appendHead(out, 4, uint64(len(it.arr)))
		for _, el := range it.arr {
			out = appendCBOR(out, el)
		}
		return out
	case cborMap:
		out = appendHead(out, 5, uint64(len(it.kvs)))
		for _, kv := range it.kvs {
			out = appendCBOR(out, kv.k)
			out = appendCBOR(out, kv.v)
		}
		return out
	case cborFalse:
		return append(out, 0xf4)
	case cborTrue:
		return append(out, 0xf5)
	default: // cborNull
		return append(out, 0xf6)
	}
}

func appendHead(out []byte, major byte, arg uint64) []byte {
	mt := major << 5
	switch {
	case arg < 24:
		return append(out, mt|byte(arg))
	case arg <= math.MaxUint8:
		return append(out, mt|24, byte(arg))
	case arg <= math.MaxUint16:
		return binary.BigEndian.AppendUint16(append(out, mt|25), uint16(arg))
	case arg <= math.MaxUint32:
		return binary.BigEndian.AppendUint32(append(out, mt|26), uint32(arg))
	default:
		return binary.BigEndian.AppendUint64(append(out, mt|27), arg)
	}
}

// Constructors, for this package's encoder and its tests.

func cborIntItem(v int64) cborItem {
	if v >= 0 {
		return cborItem{typ: cborUint, n: uint64(v)}
	}
	return cborItem{typ: cborNeg, n: uint64(-(v + 1))} //nolint:gosec // v < 0, so -(v+1) >= 0
}

func cborBytesItem(b []byte) cborItem { return cborItem{typ: cborBytes, b: b} }

func cborTextItem(s string) cborItem { return cborItem{typ: cborText, b: []byte(s)} }

func cborMapItem(kvs ...cborPair) cborItem { return cborItem{typ: cborMap, kvs: kvs} }
