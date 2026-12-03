package api

import "testing"

type cancelCounter struct {
	Driver
	cancels int
}

func (c *cancelCounter) CancelWaits() { c.cancels++ }

// Attaching the driver a mount has already does not end its waits: they are
// the ones of the mount just published. Another driver's are ended.
func TestAttachCancelsOnlyAReplacedDriver(t *testing.T) {
	m := NewMountManager()
	first, second := &cancelCounter{}, &cancelCounter{}
	m.Attach(1, first)
	m.Attach(1, first)
	if first.cancels != 0 {
		t.Errorf("attaching the same driver again cancelled its waits %d times", first.cancels)
	}
	m.Attach(1, second)
	if first.cancels != 1 || second.cancels != 0 {
		t.Errorf("replacing a driver cancelled the old one %d times and the new one %d, want 1 and 0", first.cancels, second.cancels)
	}
}
