package api

import (
	"context"
	"io"
)

// RangeReader is an optional capability implemented by drivers whose server
// can read a byte range of a remote file in one request. The dispatcher
// type-asserts on it; a driver that does not implement it has ReadAt
// refused with ErrNotSupported, never attempted.
//
// The native request is the server's own range mechanism: FTP REST, an SFTP
// offset, a WebDAV/S3/Dropbox/cloud Range header, or an SMB offset.
type RangeReader interface {
	// ReadAt returns up to length bytes of path starting at offset.
	// It returns io.EOF only when no bytes remain before the requested end:
	// offset is at or past the end of the file. A short read that still
	// delivered the bytes before the end of the file returns those bytes
	// with a nil error.
	ReadAt(ctx context.Context, path string, offset, length int64) ([]byte, error)
}

// ReadAt reads up to length bytes of path starting at offset through
// driver. It returns ErrNotSupported, having attempted nothing, when the
// driver does not implement RangeReader. It returns io.EOF only when no
// bytes remain before the requested end.
func ReadAt(ctx context.Context, driver Driver, path string, offset, length int64) ([]byte, error) {
	if offset < 0 || length < 0 {
		return nil, &DriverError{Code: 12, Message: "read-at offset and length must not be negative"}
	}
	reader, ok := driver.(RangeReader)
	if !ok {
		return nil, ErrNotSupported
	}
	if length == 0 {
		return []byte{}, nil
	}
	return reader.ReadAt(ctx, path, offset, length)
}

// ReadAtReader reads up to length bytes from an io.ReaderAt at offset,
// returning io.EOF only when no bytes remain. A shorter read that delivered
// bytes returns them with a nil error.
func ReadAtReader(r io.ReaderAt, offset, length int64) ([]byte, error) {
	if length == 0 {
		return []byte{}, nil
	}
	buf := make([]byte, length)
	n, err := r.ReadAt(buf, offset)
	if n > 0 {
		if err != nil && err != io.EOF {
			return buf[:n], err
		}
		return buf[:n], nil
	}
	if err != nil {
		return nil, err
	}
	return nil, io.EOF
}
