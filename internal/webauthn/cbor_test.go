package webauthn

import (
	"bytes"
	"encoding/hex"
	"errors"
	"runtime"
	"strings"
	"testing"
)

func mustHex(t testing.TB, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(strings.ReplaceAll(s, " ", ""))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// nest wraps inner in n one-element arrays.
func nest(n int, inner string) string { return strings.Repeat("81", n) + inner }

func TestCBORDecode(t *testing.T) {
	tests := []struct {
		name string
		in   string // hex
		want check  // "" means accepted
	}{
		// Accepted: one of each type, at each head size, minimal.
		{"uint 0", "00", ""},
		{"uint 23", "17", ""},
		{"uint 24", "1818", ""},
		{"uint 256", "190100", ""},
		{"uint 65536", "1a00010000", ""},
		{"uint 2^32", "1b0000000100000000", ""},
		{"negint -1", "20", ""},
		{"negint -257", "390100", ""},
		{"bytes", "43010203", ""},
		{"text", "6461626364", ""},
		{"text UTF-8", "62c3a9", ""},
		{"empty array", "80", ""},
		{"empty map", "a0", ""},
		{"map int and text keys", "a2 01 02 6161 f6", ""},
		{"false true null", "83 f4 f5 f6", ""},
		{"depth 4", nest(3, "80"), ""},
		{"depth 4 scalar", nest(3, "00"), ""},

		// Non-minimal integers and lengths.
		{"uint 0 in one byte", "1800", checkCBORNonMinimal},
		{"uint 23 in one byte", "1817", checkCBORNonMinimal},
		{"uint 255 in two bytes", "1900ff", checkCBORNonMinimal},
		{"uint 65535 in four bytes", "1a0000ffff", checkCBORNonMinimal},
		{"uint 2^32-1 in eight bytes", "1b00000000ffffffff", checkCBORNonMinimal},
		{"negint in one byte", "3800", checkCBORNonMinimal},
		{"bytes length non-minimal", "5801 00", checkCBORNonMinimal},
		{"text length non-minimal", "7801 61", checkCBORNonMinimal},
		{"array count non-minimal", "9801 00", checkCBORNonMinimal},
		{"map count non-minimal", "b801 01 02", checkCBORNonMinimal},

		// Indefinite lengths, reserved heads.
		{"indefinite bytes", "5f 41 00 ff", checkCBORIndefinite},
		{"indefinite text", "7f 61 61 ff", checkCBORIndefinite},
		{"indefinite array", "9f ff", checkCBORIndefinite},
		{"indefinite map", "bf ff", checkCBORIndefinite},
		{"stray break", "ff", checkCBORIndefinite},
		{"reserved 28", "1c", checkCBORReserved},
		{"reserved 30", "5e", checkCBORReserved},

		// Tags, floats, undefined, other simple values.
		{"tag 0", "c0 60", checkCBORTag},
		{"tag 24 embedded CBOR", "d818 41 00", checkCBORTag},
		{"bignum tag", "c2 41 01", checkCBORTag},
		{"half float", "f93c00", checkCBORSimple},
		{"single float", "fa3f800000", checkCBORSimple},
		{"double float", "fb3ff0000000000000", checkCBORSimple},
		{"undefined", "f7", checkCBORSimple},
		{"simple 16", "f0", checkCBORSimple},
		{"simple in one byte", "f820", checkCBORSimple},

		// Duplicate keys, key types, UTF-8, depth, trailing bytes.
		{"duplicate int keys", "a2 01 00 01 00", checkCBORDuplicate},
		{"duplicate text keys", "a2 6161 00 6161 01", checkCBORDuplicate},
		{"duplicate negint keys", "a2 20 00 20 01", checkCBORDuplicate},
		{"bytes key", "a1 4161 00", checkCBORKeyType},
		{"array key", "a1 80 00", checkCBORKeyType},
		{"bool key", "a1 f5 00", checkCBORKeyType},
		{"invalid UTF-8", "62 c328", checkCBORUTF8},
		{"lone continuation byte", "61 80", checkCBORUTF8},
		{"UTF-16 surrogate", "63 eda080", checkCBORUTF8},
		{"invalid UTF-8 key", "a1 61ff 00", checkCBORUTF8},
		{"depth 5", nest(4, "80"), checkCBORDepth},
		{"depth 5 scalar", nest(4, "00"), checkCBORDepth},
		{"depth 5 in a map", "a1 01" + nest(3, "a0"), checkCBORDepth},
		{"trailing byte", "00 00", checkCBORTrailing},
		{"trailing after map", "a0 ff", checkCBORTrailing},

		// Truncation and declared lengths beyond the input.
		{"empty input", "", checkCBORTruncated},
		{"head cut short", "19 01", checkCBORTruncated},
		{"bytes longer than input", "44 0102", checkCBORTruncated},
		{"bytes declaring 4 GiB", "5a ffffffff 00", checkCBORTruncated},
		{"text declaring 2^64-1", "7b ffffffffffffffff", checkCBORTruncated},
		{"array declaring 2^32", "9b 0000000100000000", checkCBORTruncated},
		{"map declaring more pairs than bytes", "a3 01 02", checkCBORTruncated},
		{"array missing an element", "82 00", checkCBORTruncated},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			in := mustHex(t, tt.in)
			it, err := decodeCBOR(in)
			if tt.want != "" {
				wantCheck(t, err, tt.want)
				return
			}
			if err != nil {
				t.Fatalf("refused: %v (%s)", err, checkOf(err))
			}
			if got := encodeCBOR(it); !bytes.Equal(got, in) {
				t.Fatalf("re-encoded %x, want %x", got, in)
			}
		})
	}
}

func TestCBORInputLimit(t *testing.T) {
	tests := []struct {
		name string
		size int // total input bytes
		want check
	}{
		{"exactly 16 KiB", maxInput, ""},
		{"one byte over", maxInput + 1, checkCBORSize},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// A byte string filling the input: head 59 + 2-byte length.
			n := tt.size - 3
			in := append([]byte{0x59, byte(n >> 8), byte(n)}, make([]byte, n)...) //nolint:gosec // n < 1<<16
			_, err := decodeCBOR(in)
			if tt.want == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			wantCheck(t, err, tt.want)
		})
	}
}

// TestCBORAllocationBounded: what decoding allocates grows with the bytes
// read, never with a declared length or count.
func TestCBORAllocationBounded(t *testing.T) {
	wide := func(head []byte, item byte, n int) []byte {
		return append(head, bytes.Repeat([]byte{item}, n)...)
	}
	tests := []struct {
		name string
		in   []byte
	}{
		{"bytes declaring 4 GiB", mustHex(t, "5affffffff00")},
		{"array declaring 2^64-1", mustHex(t, "9bffffffffffffffff00")},
		{"map declaring 2^32 pairs", mustHex(t, "bb00000001000000000000")},
		// The widest accepted inputs: an array and a map of one-byte items
		// filling 16 KiB.
		{"16 KiB array of zeros", wide([]byte{0x99, 0x3f, 0xfd}, 0x00, maxInput-3)},
		{"16 KiB map", func() []byte {
			pairs := (maxInput - 3) / 4
			in := []byte{0xb9, byte(pairs >> 8), byte(pairs)} //nolint:gosec // pairs < 1<<16
			for i := range pairs {
				k := i + 256                                     // two-byte uints, minimal from 256
				in = append(in, 0x19, byte(k>>8), byte(k), 0x00) //nolint:gosec // k < 1<<16
			}
			return in
		}()},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var before, after runtime.MemStats
			runtime.GC()
			runtime.ReadMemStats(&before)
			_, _ = decodeCBOR(tt.in)
			runtime.ReadMemStats(&after)
			// About 100 bytes of item per input byte at worst, and a few
			// MiB of slack for the runtime itself.
			limit := uint64(128*len(tt.in)) + 4<<20
			if got := after.TotalAlloc - before.TotalAlloc; got > limit {
				t.Fatalf("allocated %d bytes for a %d-byte input (limit %d)", got, len(tt.in), limit)
			}
		})
	}
}

func FuzzCBOR(f *testing.F) {
	for _, s := range []string{
		"00", "1818", "3901 00", "43010203", "6461626364", "83f4f5f6", "a2016161 6162f6",
		"a3 63666d74 646e6f6e65 67617474 53746d74 a0 68617574 6844617461 40",
		"5f4100ff", "c060", "f93c00", "f7", "a2010001 00", nest(4, "80"), "1800",
	} {
		f.Add(mustHex(f, s))
	}
	f.Fuzz(func(t *testing.T, in []byte) {
		it, err := decodeCBOR(in)
		if err != nil {
			var e *Error
			if !errors.As(err, &e) {
				t.Fatalf("not a refusal: %v", err)
			}
			return
		}
		// An accepted input re-encodes to itself.
		if got := encodeCBOR(it); !bytes.Equal(got, in) {
			t.Fatalf("re-encoded %x, want %x", got, in)
		}
		// Bounded allocation: every item took at least one input byte, and
		// no string is longer than the input.
		if n := countItems(it); n > len(in) {
			t.Fatalf("%d items from %d bytes", n, len(in))
		}
	})
}

func countItems(it cborItem) int {
	n := 1
	if len(it.b) > maxInput {
		return 1 << 30
	}
	for _, el := range it.arr {
		n += countItems(el)
	}
	for _, kv := range it.kvs {
		n += countItems(kv.k) + countItems(kv.v)
	}
	return n
}
