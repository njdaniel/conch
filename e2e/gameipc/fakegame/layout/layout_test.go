package layout

import "testing"

// The parts of the memory lie one behind the other without a gap or an
// overlap, and the last slot ends within the last page.
func TestPartsFitTogether(t *testing.T) {
	const page = 4096
	if Request+slotSize != Answer {
		t.Errorf("the request slot ends at %d and the answer slot begins at %d", Request+slotSize, Answer)
	}
	if Answer+slotSize != Slot(0) {
		t.Errorf("the answer slot ends at %d and the queue begins at %d", Answer+slotSize, Slot(0))
	}
	if Slot(LastSlot) != Size {
		t.Errorf("the slot behind the size begins at %d, want %d", Slot(LastSlot), Size)
	}
	pages := (Size + page - 1) / page * page
	if end := Slot(LastSlot + 1); end > pages {
		t.Errorf("the last slot ends at %d, behind the last page, which ends at %d", end, pages)
	}
	if Text(Request)+MaxText != Answer {
		t.Error("the room for a text doesn't fill its slot")
	}
	for name, pos := range map[string]int{"game heartbeat": GameHeartbeat, "server heartbeat": ServerHeartbeat} {
		if pos%8 != 0 {
			t.Errorf("%s at %d can't be written in one piece", name, pos)
		}
	}
}
