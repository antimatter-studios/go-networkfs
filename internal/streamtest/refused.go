package streamtest

import (
	"testing"

	"github.com/antimatter-studios/go-networkfs/pkg/api"
)

// RefusedMount checks that a mount refused for its config leaves the live
// mount as it was: an upload open on it goes on, and another can be opened.
func RefusedMount[I ~int32, E any, R ~int32](
	t *testing.T, mounts *api.MountManager, streams *api.Handles,
	mount func(I, *E) R, configs ...*E,
) {
	t.Helper()
	d := attach(t, mounts)
	for i, config := range configs {
		handle := open(t, streams.OpenWrite)
		mustWrite(t, streams, handle)
		if got := mount(I(mountID), config); got != 1 {
			t.Fatalf("config %d: mount = %d, want it refused with 1", i, got)
		}
		if status, err := streams.Write(handle, []byte("more")); status != api.TransferOK {
			t.Errorf("config %d: a write after the refused mount = %d, %v", i, status, err)
		}
		if status, err := streams.Commit(handle); status != api.TransferOK {
			t.Errorf("config %d: a commit after the refused mount = %d, %v", i, status, err)
		}
		if d.published != i+1 || d.aborted != 0 {
			t.Fatalf("config %d: published %d times and aborted %d, want %d and 0", i, d.published, d.aborted, i+1)
		}
	}
}
