package api

import "context"

// ErrNotSupported reports that the driver does not implement an optional
// capability. The operation was not attempted.
var ErrNotSupported = &DriverError{Code: 10, Message: "operation not supported by this driver"}

// Readlinker is an optional capability implemented by drivers whose server can
// read the target of a symbolic link. The dispatcher type-asserts on it; a
// driver that does not implement it has Readlink refused with
// ErrNotSupported, never attempted.
type Readlinker interface {
	// Readlink returns the target stored in the symbolic link at path, as
	// the server reports it, without resolving it to an absolute path.
	Readlink(ctx context.Context, path string) (string, error)
}

// Symlinker is an optional capability implemented by drivers whose server can
// create a symbolic link. The dispatcher type-asserts on it; a driver that
// does not implement it has Symlink refused with ErrNotSupported, never
// attempted.
type Symlinker interface {
	// Symlink creates linkPath as a symbolic link whose stored target is
	// target. target is stored verbatim: a relative target is resolved by
	// the server from linkPath's directory, not from the driver's root.
	Symlink(ctx context.Context, target, linkPath string) error
}

// Readlink reads the symbolic link at path through driver. It returns
// ErrNotSupported, having attempted nothing, when the driver does not
// implement Readlinker.
func Readlink(ctx context.Context, driver Driver, path string) (string, error) {
	reader, ok := driver.(Readlinker)
	if !ok {
		return "", ErrNotSupported
	}
	return reader.Readlink(ctx, path)
}

// Symlink creates linkPath pointing at target through driver. It returns
// ErrNotSupported, having attempted nothing, when the driver does not
// implement Symlinker.
func Symlink(ctx context.Context, driver Driver, target, linkPath string) error {
	linker, ok := driver.(Symlinker)
	if !ok {
		return ErrNotSupported
	}
	return linker.Symlink(ctx, target, linkPath)
}
