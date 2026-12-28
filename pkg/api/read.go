package api

import (
	"context"
	"errors"
	"io"
	"sync"
)

// ReadFileContext returns the contents of the file at path. ctx covers the
// whole download: when it ends first, ReadFileContext returns an error
// wrapping ctx.Err() without waiting for the server, and closes the download.
// It never returns part of a file.
func ReadFileContext(ctx context.Context, driver Driver, path string) ([]byte, error) {
	reader, err := driver.OpenFile(ctx, path)
	if err != nil {
		return nil, err
	}
	closeReader := sync.OnceValue(reader.Close)
	// Closing a download is what ends a read that is stuck on the network.
	stop := context.AfterFunc(ctx, func() { _ = closeReader() })
	data, err := race(ctx, func() ([]byte, error) {
		// Only io.EOF ends a read cleanly; io.ReadAll does not report it. Any
		// other error, io.ErrUnexpectedEOF from a body cut short of its
		// Content-Length included, fails the call.
		data, readErr := io.ReadAll(reader)
		return data, errors.Join(readErr, closeReader())
	})
	if ctx.Err() == nil {
		// Stopping after the context has ended can cancel the callback that
		// closes the download: race sees the done channel close before the
		// context cancels its children, and stop wins that child's chance to
		// run. When the context ended, leave the callback to close it.
		stop()
	}
	if err != nil {
		return nil, endedBy(ctx, err)
	}
	return data, nil
}
