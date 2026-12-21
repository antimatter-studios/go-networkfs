package api

import (
	"context"
	"errors"
	"io"
)

func WriteFile(driver Driver, mountID int, path string, data []byte) error {
	return WriteFileContext(context.Background(), driver, mountID, path, data)
}

// WriteFileContext is WriteFile with a context passed to the driver.
func WriteFileContext(ctx context.Context, driver Driver, mountID int, path string, data []byte) error {
	writer, err := driver.CreateFile(ctx, mountID, path)
	if err != nil {
		return err
	}
	written, writeErr := writer.Write(data)
	if writeErr == nil && written != len(data) {
		writeErr = io.ErrShortWrite
	}
	return errors.Join(writeErr, writer.Close())
}
