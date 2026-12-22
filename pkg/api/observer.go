package api

import (
	"context"
	"errors"
	"time"
)

// ErrMountEnded is what an operation still running when its mount was
// unmounted or replaced is reported to an Observer with.
var ErrMountEnded = errors.New("mount ended: it was unmounted or replaced")

// Observer is told when each operation of a mount starts and ends.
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

// WithObserver is a stub: it attaches nothing.
func WithObserver(ctx context.Context, _ Observer) context.Context { return ctx }

// ObserverFromContext is a stub: it always returns the one that does nothing.
func ObserverFromContext(context.Context) Observer { return NopObserver{} }
