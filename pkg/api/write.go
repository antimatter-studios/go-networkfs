package api

import (
	"context"
	"errors"
	"io"
)

func WriteFile(driver Driver, path string, data []byte) error {
	return WriteFileContext(context.Background(), driver, path, data)
}

// WriteFileContext is WriteFile with a context that covers the whole write.
// When ctx ends first it returns an error wrapping ctx.Err() without waiting
// for the server. A file that driver has not begun to send is then abandoned,
// but one already on its way may still replace the file at path.
func WriteFileContext(ctx context.Context, driver Driver, path string, data []byte) error {
	writer, err := driver.CreateFile(ctx, path)
	if err != nil {
		return err
	}
	return writeAll(ctx, writer, data)
}

// writeAll writes data to writer and closes it, waiting no longer than ctx.
// data must not change afterwards: a write that ctx ended may still read it.
func writeAll(ctx context.Context, writer io.WriteCloser, data []byte) error {
	_, err := race(ctx, func() (struct{}, error) {
		written, writeErr := writer.Write(data)
		if writeErr == nil && written != len(data) {
			writeErr = io.ErrShortWrite
		}
		if ctx.Err() != nil {
			// The caller has been told this failed: do not publish it.
			return struct{}{}, errors.Join(ctx.Err(), writeErr, AbortWrite(writer))
		}
		return struct{}{}, errors.Join(writeErr, writer.Close())
	})
	return endedBy(ctx, err)
}

// endedBy returns err, wrapping ctx.Err() when ctx has ended: a driver whose
// connection was closed for that reason reports the connection instead.
func endedBy(ctx context.Context, err error) error {
	if err == nil || ctx.Err() == nil || IsContextError(err) || errors.Is(err, ErrPreconditionFailed) {
		return err
	}
	return errors.Join(ctx.Err(), err)
}
