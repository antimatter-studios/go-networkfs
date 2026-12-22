package api

import "context"

// RenameOverer is an optional capability implemented by drivers whose server
// can atomically move oldPath to newPath, replacing an existing target.
//
// The move is one operation on the server: a concurrent reader observes either
// the old target or the source's contents at newPath, never a missing newPath,
// and a failed move leaves oldPath and an existing newPath as they were.
// A driver that cannot guarantee that replacement does not implement this
// capability; it never emulates it with a remove followed by a rename.
type RenameOverer interface {
	// RenameOver moves oldPath to newPath, replacing newPath if it exists,
	// atomically as the server supports it. An error matching
	// ErrNotSupported reports that the server cannot guarantee the
	// replacement, and nothing was changed.
	RenameOver(ctx context.Context, oldPath, newPath string) error
}

// RenameOver moves oldPath to newPath through driver, replacing an existing
// target. It returns ErrNotSupported, having attempted nothing, when the driver
// does not implement RenameOverer; the operation is never emulated with a
// remove followed by a rename.
func RenameOver(ctx context.Context, driver Driver, oldPath, newPath string) error {
	mover, ok := driver.(RenameOverer)
	if !ok {
		return ErrNotSupported
	}
	return mover.RenameOver(ctx, oldPath, newPath)
}
