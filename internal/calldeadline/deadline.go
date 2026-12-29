// Package calldeadline holds the deadlines of one C archive's calls. Every
// archive uses it, so the unified library and the per-driver ones agree on
// where a deadline comes from.
package calldeadline

import (
	"context"
	"math"
	"os"
	"strconv"
	"sync"
	"time"
)

// Env is the environment variable that gives calls a deadline when neither
// their mount nor the archive's setter does.
const Env = "NETWORKFS_CALL_TIMEOUT_MS"

// Deadlines are an archive's. The zero value gives calls no deadline.
type Deadlines struct {
	mu       sync.RWMutex
	mounts   map[int]int
	fallback int
}

// SetDefault sets the deadline of calls on mounts without one of their own.
// Zero or less clears it.
func (d *Deadlines) SetDefault(ms int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.fallback = ms
}

// Configure takes a mount's own deadline from deadline_ms in its config. An
// absent or invalid value changes nothing, and zero leaves it to the default.
func (d *Deadlines) Configure(mountID int, config map[string]string) {
	ms, err := strconv.Atoi(config["deadline_ms"])
	if err != nil || ms < 0 {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.mounts == nil {
		d.mounts = make(map[int]int)
	}
	d.mounts[mountID] = ms
}

// Forget drops an unmounted mount's own deadline.
func (d *Deadlines) Forget(mountID int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	delete(d.mounts, mountID)
}

// Context returns the context of one call on a mount: its own deadline, else
// the default, else the environment's, else none.
func (d *Deadlines) Context(mountID int) (context.Context, context.CancelFunc) {
	d.mu.RLock()
	ms := d.mounts[mountID]
	if ms == 0 {
		ms = d.fallback
	}
	d.mu.RUnlock()
	if ms == 0 {
		if n, err := strconv.Atoi(os.Getenv(Env)); err == nil {
			ms = n
		}
	}
	if ms > 0 {
		return context.WithTimeout(context.Background(), millisToDuration(ms))
	}
	return context.Background(), func() {}
}

// millisToDuration converts a positive millisecond count without overflowing
// time.Duration into a negative or already-expired deadline.
func millisToDuration(ms int) time.Duration {
	const maxMillis = math.MaxInt64 / int64(time.Millisecond)
	if int64(ms) > maxMillis {
		return time.Duration(math.MaxInt64)
	}
	return time.Duration(ms) * time.Millisecond
}
