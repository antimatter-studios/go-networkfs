package mountslot

import (
	"errors"
	"testing"

	"github.com/antimatter-studios/go-networkfs/pkg/api"
)

// A mount is closed once, by its last user, or at once when it has none.
func TestSlotClosesEachMountOnce(t *testing.T) {
	var slot Slot[int]
	closed := map[int]int{}
	mount := func(id int) {
		slot.Replace(id, &api.MountStats{}, func() error { closed[id]++; return nil }, nil)
	}
	mount(1)
	value, first := slot.Acquire()
	_, second := slot.Acquire()
	if value != 1 {
		t.Fatalf("acquired %d", value)
	}
	mount(2)
	mount(3)
	if closed[1] != 0 || closed[2] != 1 {
		t.Errorf("after two remounts: %v", closed)
	}
	first()
	if closed[1] != 0 {
		t.Error("a mount still in use was closed")
	}
	second()
	_, last := slot.Acquire()
	if err := slot.Clear(); err != nil {
		t.Fatal(err)
	}
	if err := slot.Clear(); err != nil {
		t.Fatal(err)
	}
	if closed[3] != 0 {
		t.Error("an unmounted session still in use was closed")
	}
	last()
	for id := 1; id <= 3; id++ {
		if closed[id] != 1 {
			t.Errorf("mount %d was closed %d times", id, closed[id])
		}
	}
	if _, release := slot.Acquire(); release != nil {
		t.Error("an empty slot was acquired")
	}
}

func TestSlotClearReportsTheCloseError(t *testing.T) {
	var slot Slot[int]
	want := errors.New("close")
	slot.Replace(1, nil, func() error { return want }, nil)
	if err := slot.Clear(); err != want {
		t.Errorf("Clear = %v", err)
	}
}
