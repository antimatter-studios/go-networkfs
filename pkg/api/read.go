package api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
)

// MaxReadFileSize is the most data ReadFileContext, and so the C ABI's
// whole-file openfile exports, will hold in memory. Larger files must be read
// through the streaming transfer exports.
const MaxReadFileSize int64 = 64 << 20

// ErrFileTooLarge reports that a file exceeded MaxReadFileSize.
var ErrFileTooLarge = errors.New("file exceeds maximum read limit")

// ReadFileContext returns the contents of the file at path. ctx covers the
// whole download: when it ends first, ReadFileContext returns an error
// wrapping ctx.Err() without waiting for the server, and closes the download.
// It never returns part of a file. A file larger than MaxReadFileSize fails
// with an error wrapping ErrFileTooLarge rather than being read unbounded.
func ReadFileContext(ctx context.Context, driver Driver, path string) ([]byte, error) {
	reader, err := driver.OpenFile(ctx, path)
	if err != nil {
		return nil, err
	}
	closeReader := sync.OnceValue(reader.Close)
	// Closing a download is what ends a read that is stuck on the network.
	closed := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		defer close(closed)
		_ = closeReader()
	})
	data, err := race(ctx, func() ([]byte, error) {
		// Only io.EOF ends a read cleanly; io.ReadAll does not report it. Any
		// other error, io.ErrUnexpectedEOF from a body cut short of its
		// Content-Length included, fails the call. One extra byte tells an
		// exactly-at-limit file from an oversized one.
		data, readErr := io.ReadAll(io.LimitReader(reader, MaxReadFileSize+1))
		closeErr := closeReader()
		if readErr == nil && int64(len(data)) > MaxReadFileSize {
			data = nil
			readErr = fmt.Errorf("%w: over %d bytes", ErrFileTooLarge, MaxReadFileSize)
		}
		return data, errors.Join(readErr, closeErr)
	})
	if ctx.Err() == nil {
		// Stopping after the context has ended can cancel the callback that
		// closes the download: race sees the done channel close before the
		// context cancels its children, and stop wins that child's chance to
		// run. When the context ended, leave the callback to close it and
		// wait for the close to finish before returning.
		stop()
	} else {
		<-closed
	}
	if err != nil {
		return nil, endedBy(ctx, err)
	}
	return data, nil
}
