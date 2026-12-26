//go:build windows && amd64

package winmem

import (
	"fmt"
	"sync/atomic"
	"unsafe"

	"golang.org/x/sys/windows"
)

// View is mapped memory. A position is counted in bytes from the beginning. A
// position outside the view, or one that a number of that size can't have in
// one piece, is a mistake of the caller and panics, as with a slice.
type View struct {
	base unsafe.Pointer
	size int
}

// Map maps size bytes from the beginning, or everything with 0. The view is as
// long as Windows says, which is always whole pages.
func (s *Section) Map(rights uint32, size uintptr) (*View, error) {
	addr, err := windows.MapViewOfFile(s.h, rights, 0, 0, size)
	if err != nil {
		return nil, wrap("MapViewOfFile", err)
	}
	var info windows.MemoryBasicInformation
	if err := windows.VirtualQuery(addr, &info, unsafe.Sizeof(info)); err != nil { // #nosec G103 -- Windows asks for the size of the structure
		_ = windows.UnmapViewOfFile(addr)
		return nil, wrap("VirtualQuery", err)
	}
	// The address comes from Windows and not from Go's memory, so the garbage
	// collector never moves it. Reading it back as a pointer is how x/sys does
	// this too.
	base := *(*unsafe.Pointer)(unsafe.Pointer(&addr))         // #nosec G103 -- turns the address of the view into a pointer
	return &View{base: base, size: int(info.RegionSize)}, nil // #nosec G115 -- a mapped view is far below 2^63 bytes
}

// Len is the length of the view in bytes.
func (v *View) Len() int { return v.size }

// Unmap ends the view.
func (v *View) Unmap() error {
	if err := windows.UnmapViewOfFile(uintptr(v.base)); err != nil {
		return wrap("UnmapViewOfFile", err)
	}
	v.base, v.size = nil, 0
	return nil
}

func (v *View) at(pos, n int) unsafe.Pointer {
	if pos < 0 || n < 0 || pos > v.size-n {
		panic(fmt.Sprintf("winmem: %d bytes at %d are outside a view of %d", n, pos, v.size))
	}
	return unsafe.Add(v.base, pos) // #nosec G103 -- the position was checked against the view
}

func (v *View) number(pos, n int) unsafe.Pointer {
	if pos%n != 0 {
		panic(fmt.Sprintf("winmem: a number of %d bytes at %d can't be read or written in one piece", n, pos))
	}
	return v.at(pos, n)
}

// Load8 reads a number of 1 byte.
//
//go:noinline
func (v *View) Load8(pos int) uint8 { return *(*uint8)(v.number(pos, 1)) }

// Store8 writes a number of 1 byte.
//
//go:noinline
func (v *View) Store8(pos int, x uint8) { *(*uint8)(v.number(pos, 1)) = x }

// Load16 reads a number of 2 bytes in one piece.
//
//go:noinline
func (v *View) Load16(pos int) uint16 { return *(*uint16)(v.number(pos, 2)) }

// Store16 writes a number of 2 bytes in one piece.
//
//go:noinline
func (v *View) Store16(pos int, x uint16) { *(*uint16)(v.number(pos, 2)) = x }

// Load32 reads a number of 4 bytes in one piece.
func (v *View) Load32(pos int) uint32 { return atomic.LoadUint32((*uint32)(v.number(pos, 4))) }

// Store32 writes a number of 4 bytes in one piece.
func (v *View) Store32(pos int, x uint32) { atomic.StoreUint32((*uint32)(v.number(pos, 4)), x) }

// Load64 reads a signed number of 8 bytes in one piece.
func (v *View) Load64(pos int) int64 { return atomic.LoadInt64((*int64)(v.number(pos, 8))) }

// Store64 writes a signed number of 8 bytes in one piece.
func (v *View) Store64(pos int, x int64) { atomic.StoreInt64((*int64)(v.number(pos, 8)), x) }

// Read copies len(dst) bytes out of the memory.
func (v *View) Read(dst []byte, pos int) {
	copy(dst, unsafe.Slice((*byte)(v.at(pos, len(dst))), len(dst))) // #nosec G103 -- the range was checked against the view
}

// Write copies src into the memory.
func (v *View) Write(pos int, src []byte) {
	copy(unsafe.Slice((*byte)(v.at(pos, len(src))), len(src)), src) // #nosec G103 -- the range was checked against the view
}
