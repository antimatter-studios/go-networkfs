package api

import (
	"context"
	"errors"
	"time"
)

// ErrMountEnded is what an operation still running when its mount was
// unmounted or replaced is reported to an Observer with.
var ErrMountEnded = errors.New("mount ended: it was unmounted or replaced")

// Observer is told when each operation of a mount starts and ends, so that a
// host can export its latency and errors as metrics or traces. Attach one with
// WithObserver.
//
// op is the operation in snake case: mount, unmount, stat, list_dir,
// open_file, create_file, mkdir, remove, rename, and of the optional
// capabilities read_at, checksum, get_thumbnail, symlink, readlink, statfs,
// refresh_token, rename_over, create_file_if_match, remove_if_match and
// rename_if_match. An
// open file adds read, write, close and abort, one for each call.
//
// path is the path the driver was called with: for a rename the old one, for a
// symlink the link's, for an open file the one it was opened with, and "" for
// mount and unmount. Paths and errors are not redacted: what of them leaves the
// host is the observer's to decide.
//
// err is the error the operation returned. A read that reached the end of the
// file did not fail, and has none. duration is how long the caller waited; a
// streamed listing leaves out the time its caller spent on the entries.
//
// Every OpStart is followed by one OpEnd with the same op and path. Operations
// that run at once are reported at once, so an observer must be safe for
// concurrent use. The end of a mount ends what is still running on it with
// ErrMountEnded, and then the unmount itself: once Unmount has returned, or a
// Mount that replaced the mount, there are no more callbacks. A file still
// open then can be used as before, unobserved.
//
// An observer is called while the driver works, and the mount's end waits for
// it: it must be quick, and must not use the mount.
type Observer interface {
	OpStart(op, path string)
	OpEnd(op, path string, err error, duration time.Duration)
}

// NopObserver is the Observer that does nothing.
type NopObserver struct{}

// OpStart implements Observer.
func (NopObserver) OpStart(string, string) {}

// OpEnd implements Observer.
func (NopObserver) OpEnd(string, string, error, time.Duration) {}

type observerKey struct{}

// WithObserver returns a context that attaches observer to the mount made with
// it, by a driver's Mount or by MountManager.Mount. The mount keeps it until it
// ends; the contexts of later operations do not change it. Without one, or with
// nil, a mount is not observed.
func WithObserver(ctx context.Context, observer Observer) context.Context {
	return context.WithValue(ctx, observerKey{}, observer)
}

// ObserverFromContext returns the observer WithObserver attached, for a
// driver's Mount. It is never nil: without one it is NopObserver.
func ObserverFromContext(ctx context.Context) Observer {
	if observer, _ := ctx.Value(observerKey{}).(Observer); observer != nil {
		return observer
	}
	return NopObserver{}
}
