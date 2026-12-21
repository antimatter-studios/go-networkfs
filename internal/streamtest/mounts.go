package streamtest

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/antimatter-studios/go-networkfs/pkg/api"
)

// connection is a driver with one connection, as these archives have. It
// records the mount it was last connected for, and any overlap of two calls
// that change it.
type connection struct {
	api.Driver
	busy     atomic.Int32
	overlaps atomic.Int32
	current  atomic.Bool // false once unmounted
}

func (c *connection) change(connected bool) {
	if c.busy.Add(1) > 1 {
		c.overlaps.Add(1)
	}
	c.current.Store(connected)
	time.Sleep(5 * time.Millisecond)
	c.busy.Add(-1)
}

func (c *connection) Mount(_ context.Context, _ map[string]string) error {
	c.change(true)
	return nil
}
func (c *connection) Unmount(context.Context) error { c.change(false); return nil }

// ConcurrentMounts checks that mounts and unmounts of an archive take turns,
// so that the only mount ID its transfers open on is the one its connection
// was made for. use replaces the archive's driver and returns the one it had.
func ConcurrentMounts[I ~int32, E any, R ~int32](
	t *testing.T, mounts *api.MountManager, use func(api.Driver) api.Driver,
	config *E, mount func(I, *E) R, unmount func(I) R,
) {
	t.Helper()
	c := &connection{}
	real := use(c)
	t.Cleanup(func() { mounts.DetachAll(); use(real) })

	const callers = 8
	var wg sync.WaitGroup
	for id := 1; id <= callers; id++ {
		wg.Go(func() {
			for range 4 {
				mount(I(id), config)
				if id == callers {
					unmount(I(id))
				}
			}
		})
	}
	wg.Wait()
	if n := c.overlaps.Load(); n != 0 {
		t.Errorf("%d mounts or unmounts ran beside another", n)
	}
	attached := 0
	for id := 1; id <= callers; id++ {
		_, release, ok := mounts.Acquire(id)
		release()
		if ok {
			attached++
		}
	}
	if attached > 1 {
		t.Errorf("%d mounts are attached after concurrent mounts", attached)
	}
	if connected := c.current.Load(); connected != (attached != 0) {
		t.Errorf("connected: %v, attached mounts: %d", connected, attached)
	}
}
