// Package layout holds what the fake game knows about the shared objects:
// their names, the rights it asks for, and every size and position in the
// memory (spec-adapter 3.1 and 3.2, G-101, G-103, G-406).
//
// The test server doesn't use it. It has numbers of its own, so that a mistake
// here shows in the H tests.
package layout

// The four objects, in the order in which the game opens them.
const (
	RequestEvent = `Local\TFARSHAMEM_EVTREQ`
	AnswerEvent  = `Local\TFARSHAMEM_EVTRESP`
	Lock         = `Local\TFARSHAMEM_MTX`
	Memory       = `Local\TFARSHAMEM`
)

// The rights that the game asks for (G-101), as Windows numbers them.
const (
	synchronize      = 0x0010_0000
	eventModifyState = 0x0000_0002
	fileMapWrite     = 0x0000_0002

	EventRights  uint32 = synchronize | eventModifyState
	LockRights   uint32 = synchronize
	MemoryRights uint32 = fileMapWrite
)

// Size is how much of the memory the game maps (G-103).
const Size = 618_624

// The fields at the beginning of the memory. The game reads and writes no
// others.
const (
	Count           = 4  // 2 bytes, unsigned
	GameHeartbeat   = 8  // 8 bytes, signed
	ServerHeartbeat = 16 // 8 bytes, signed
	Settings        = 24 // 1 byte
)

// A slot is the length of a text and room for the text behind it.
const (
	slotSize   = 2048
	lengthSize = 4
	MaxText    = slotSize - lengthSize

	Request = 128  // the slot for one question
	Answer  = 2176 // the slot for one answer
	queue   = 4224 // the first slot of the queue

	// LastSlot is the highest slot that the game fills (G-406). It lies behind
	// Size, in the rest of the last page.
	LastSlot = 300
)

// Slot is the position of a slot of the queue, counted from 0.
func Slot(n int) int { return queue + n*slotSize }

// Text is the position of the text in the slot that begins at pos.
func Text(pos int) int { return pos + lengthSize }
