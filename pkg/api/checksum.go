package api

import "context"

// ErrUnsupportedAlgorithm reports that the driver cannot compute the
// requested checksum algorithm. Nothing was downloaded or hashed.
var ErrUnsupportedAlgorithm = &DriverError{Code: 11, Message: "unsupported checksum algorithm"}

// Checksumer is an optional capability implemented by drivers whose server
// can compute a checksum of a remote file without downloading it. The
// dispatcher type-asserts on it; a driver that does not implement it has
// Checksum refused with ErrNotSupported, never attempted.
//
// A driver that implements the capability but cannot compute the requested
// algorithm returns an error matching ErrUnsupportedAlgorithm.
type Checksumer interface {
	// Checksum returns the checksum of path computed by the server for
	// algorithm, as lowercase hexadecimal. An empty algorithm asks for
	// the strongest the server offers.
	Checksum(ctx context.Context, path, algorithm string) (string, error)
}

// Checksum asks driver for a server-computed checksum of path using
// algorithm. It returns ErrNotSupported, having attempted nothing and
// downloaded nothing, when the driver does not implement Checksumer.
func Checksum(ctx context.Context, driver Driver, path, algorithm string) (string, error) {
	checksummer, ok := driver.(Checksumer)
	if !ok {
		return "", ErrNotSupported
	}
	return checksummer.Checksum(ctx, path, algorithm)
}
