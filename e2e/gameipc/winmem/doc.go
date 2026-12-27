// Package winmem calls Windows for the test programs under e2e/gameipc: named
// events, a named mutex, shared memory, and the clock that all test programs
// share.
//
// It knows no name, size, position or meaning. The caller gives the names, the
// sizes, the rights and every position, so two programs that use this package
// still have nothing in common that could be wrong in the same way.
//
// It is the only package under e2e/gameipc that imports unsafe. It uses it to
// call the Windows functions that golang.org/x/sys/windows doesn't have, to map
// the memory, and to read and write at the positions that the caller gives.
//
// Everything but this comment builds only for 64-bit Windows: there an aligned
// number of up to 8 bytes is read and written in one piece.
package winmem
