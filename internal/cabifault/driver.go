// Package cabifault is a driver whose transfers fail in the ways a real one
// can, so the C harness test/cabi/faults.c can ask each archive's exports what
// they report. It is linked only into an archive built with the cabifaults
// tag, never into one that ships.
package cabifault

import (
	"bytes"
	"context"
	"errors"
	"io"

	"github.com/antimatter-studios/go-networkfs/pkg/api"
)

var errLost = errors.New("connection lost")

// Contents is what /whole holds.
const Contents = "0123456789"

// Driver fails according to the path asked for. It implements api.Driver, and
// counts the writes that reached a writer.
type Driver struct {
	api.Driver
	Writes int
}

// reader hands out data and then ends with end, and closes with closeErr.
type reader struct {
	data          *bytes.Reader
	end, closeErr error
}

func (r *reader) Read(p []byte) (int, error) {
	if r.data.Len() == 0 {
		return 0, r.end
	}
	return r.data.Read(p)
}

func (r *reader) Close() error { return r.closeErr }

func open(data string, end, closeErr error) (io.ReadCloser, error) {
	return &reader{data: bytes.NewReader([]byte(data)), end: end, closeErr: closeErr}, nil
}

// Mount and Unmount let the archive's exports, which route by mount ID,
// reach this driver through the mount ID the C harnesses use.
func (d *Driver) Mount(context.Context, map[string]string) error { return nil }
func (d *Driver) Unmount(context.Context) error                  { return nil }

// Stat waits for its context to end on /hung, as on a server that never
// answers, and fails at once for every other path.
func (d *Driver) Stat(ctx context.Context, path string) (api.FileInfo, error) {
	if path == "/hung" {
		<-ctx.Done()
		return api.FileInfo{}, ctx.Err()
	}
	return api.FileInfo{}, errLost
}

// OpenFile serves /whole and /empty; /cut-short and /broken fail after three
// bytes, /bad-close fails when closed, and anything else cannot be opened.
func (d *Driver) OpenFile(_ context.Context, path string) (io.ReadCloser, error) {
	switch path {
	case "/whole":
		return open(Contents, io.EOF, nil)
	case "/empty":
		return open("", io.EOF, nil)
	case "/cut-short":
		return open(Contents[:3], io.ErrUnexpectedEOF, nil)
	case "/broken":
		return open(Contents[:3], errLost, nil)
	case "/bad-close":
		return open(Contents, io.EOF, errLost)
	}
	return nil, api.ErrNotFound
}

// ListDir fails for every path.
func (d *Driver) ListDir(context.Context, string) ([]api.FileInfo, error) {
	return nil, errLost
}

type writer struct {
	driver             *Driver
	writeErr, closeErr error
	short              bool
}

func (w *writer) Write(p []byte) (int, error) {
	w.driver.Writes++
	switch {
	case w.writeErr != nil:
		return 0, w.writeErr
	case w.short:
		return len(p) / 2, nil
	}
	return len(p), nil
}

func (w *writer) Close() error { return w.closeErr }

// CreateFile accepts /whole; /bad-write fails the write, /short-write takes
// half of it, /bad-close fails when closed -- where a staged upload is
// rejected -- and anything else cannot be created.
func (d *Driver) CreateFile(_ context.Context, path string) (io.WriteCloser, error) {
	switch path {
	case "/whole":
		return &writer{driver: d}, nil
	case "/bad-write":
		return &writer{driver: d, writeErr: errLost}, nil
	case "/short-write":
		return &writer{driver: d, short: true}, nil
	case "/bad-close":
		return &writer{driver: d, closeErr: errLost}, nil
	}
	return nil, api.ErrNotFound
}
