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
	current  atomic.Int32 // 0 once unmounted
}

func (c *connection) change(to int) {
	if c.busy.Add(1) > 1 {
		c.overlaps.Add(1)
	}
	c.current.Store(int32(to))
	time.Sleep(5 * time.Millisecond)
	c.busy.Add(-1)
}

func (c *connection) Mount(_ context.Context, id int, _ map[string]string) error {
	c.change(id)
	return nil
}
func (c *connection) Unmount(context.Context, int) error { c.change(0); return nil }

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
	for id := 1; id <= callers; id++ {
		_, release, ok := mounts.Acquire(id)
		release()
		if connected := int(c.current.Load()) == id; ok != connected {
			t.Errorf("mount %d is attached: %v, connected: %v", id, ok, connected)
		}
	}
}
