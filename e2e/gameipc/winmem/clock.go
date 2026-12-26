//go:build windows && amd64

package winmem

import (
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

var frequency = sync.OnceValue(func() int64 {
	var f int64
	// Both performance functions can't fail on any Windows that Go supports.
	_, _, _ = procPerformanceFrequency.Call(uintptr(unsafe.Pointer(&f))) // #nosec G103 -- the function writes its number through a pointer, and x/sys doesn't have it
	return f
})

// Clock is Windows' performance counter in whole nanoseconds. It never goes
// back, and every program on the computer reads the same one.
func Clock() int64 {
	var ticks int64
	_, _, _ = procPerformanceCounter.Call(uintptr(unsafe.Pointer(&ticks))) // #nosec G103 -- the function writes its number through a pointer, and x/sys doesn't have it
	return nanoseconds(ticks, frequency())
}

// nanoseconds keeps the seconds and the rest apart, because ticks times a
// billion doesn't fit into 64 bits after some hours.
func nanoseconds(ticks, perSecond int64) int64 {
	const second = 1_000_000_000
	return ticks/perSecond*second + ticks%perSecond*second/perSecond
}

// FileTime is the UTC clock as Windows counts it: steps of 100 nanoseconds
// since 1601.
func FileTime() int64 {
	var t windows.Filetime
	windows.GetSystemTimePreciseAsFileTime(&t)
	return int64(t.HighDateTime)<<32 | int64(t.LowDateTime)
}

// BothClocks reads the two clocks at the same moment: the UTC clock between two
// readings of the shared one, of which it returns the middle. Of several tries
// the closest counts.
func BothClocks() (clock, fileTime int64) {
	best := int64(-1)
	for range 5 {
		before := Clock()
		ft := FileTime()
		after := Clock()
		if best < 0 || after-before < best {
			best, clock, fileTime = after-before, before+(after-before)/2, ft
		}
	}
	return clock, fileTime
}
