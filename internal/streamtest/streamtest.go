// Package streamtest checks one archive's streaming exports from that
// archive's own tests, without a server.
//
// A test file may not import "C", so the exports' C types are inferred.
package streamtest

import (
	"context"
	"io"
	"testing"

	"github.com/antimatter-studios/go-networkfs/pkg/api"
)

const mountID = 4242

// driver records what its uploads are told. Only the calls a transfer makes
// are implemented.
type driver struct {
	api.Driver
	published, aborted int
	written            []byte
}

func (d *driver) OpenFile(context.Context, int, string) (io.ReadCloser, error) { return reader{}, nil }

func (d *driver) CreateFile(context.Context, int, string) (io.WriteCloser, error) {
	return &writer{d}, nil
}

func (d *driver) Unmount(context.Context, int) error { return nil }

// reader never ends.
type reader struct{}

func (reader) Read(p []byte) (int, error) { return len(p), nil }
func (reader) Close() error               { return nil }

type writer struct{ d *driver }

func (w *writer) Write(p []byte) (int, error) {
	w.d.written = append(w.d.written, p...)
	return len(p), nil
}
func (w *writer) Close() error { w.d.published++; return nil }
func (w *writer) Abort() error { w.d.aborted++; return nil }

// BadBuffer checks that a call refused for its buffer ends the transfer's
// prospects: an upload is never published and a download never read on.
func BadBuffer[H ~int64, B, E any, S ~uint64, R ~int32](
	t *testing.T, mounts *api.MountManager, streams *api.Handles,
	write func(H, *B, S, **E) R, commit func(H, **E) R, read func(H, *B, S, *S, **E) R,
) {
	t.Helper()
	var one B
	cases := []struct {
		name string
		data *B
		size S
	}{
		{"missing", nil, 4},
		{"too long", &one, 1 << 63},
	}
	for _, c := range cases {
		t.Run("write "+c.name, func(t *testing.T) {
			d := attach(t, mounts)
			handle := open(t, streams.OpenWrite)
			mustWrite(t, streams, handle)
			if got := write(H(handle), c.data, c.size, nil); got != api.TransferFailed {
				t.Fatalf("write = %d, want %d", got, api.TransferFailed)
			}
			if status, err := streams.Write(handle, []byte("more")); status != api.TransferFailed {
				t.Errorf("a later write = %d, %v: the upload was not failed", status, err)
			}
			if got := commit(H(handle), nil); got != api.TransferFailed {
				t.Errorf("commit = %d, want %d", got, api.TransferFailed)
			}
			if d.published != 0 || d.aborted != 1 {
				t.Errorf("published %d times and aborted %d, want 0 and 1", d.published, d.aborted)
			}
		})
		t.Run("read "+c.name, func(t *testing.T) {
			attach(t, mounts)
			handle := open(t, streams.OpenRead)
			var n S
			if got := read(H(handle), c.data, c.size, &n, nil); got != api.TransferFailed || n != 0 {
				t.Fatalf("read = %d with %d bytes, want %d with none", got, n, api.TransferFailed)
			}
			mustFailRead(t, streams, handle)
		})
	}
	t.Run("read without a length", func(t *testing.T) {
		attach(t, mounts)
		handle := open(t, streams.OpenRead)
		if got := read(H(handle), &one, 1, nil, nil); got != api.TransferFailed {
			t.Fatalf("read = %d, want %d", got, api.TransferFailed)
		}
		mustFailRead(t, streams, handle)
	})
	t.Run("an empty write is not a failure", func(t *testing.T) {
		d := attach(t, mounts)
		handle := open(t, streams.OpenWrite)
		mustWrite(t, streams, handle)
		if got := write(H(handle), nil, 0, nil); got != api.TransferOK {
			t.Fatalf("empty write = %d", got)
		}
		if got := commit(H(handle), nil); got != api.TransferOK || d.published != 1 || string(d.written) != "good" {
			t.Errorf("commit = %d, published %d times with %q", got, d.published, d.written)
		}
	})
	t.Run("a download's handle is left readable by a refused write", func(t *testing.T) {
		attach(t, mounts)
		handle := open(t, streams.OpenRead)
		if got := write(H(handle), nil, 4, nil); got != api.TransferFailed {
			t.Fatalf("write = %d, want %d", got, api.TransferFailed)
		}
		if n, status, err := streams.Read(handle, make([]byte, 1)); n != 1 || status != api.TransferOK {
			t.Errorf("read = %d bytes, %d, %v", n, status, err)
		}
	})
}

func attach(t *testing.T, mounts *api.MountManager) *driver {
	t.Helper()
	d := &driver{}
	mounts.Attach(mountID, d)
	t.Cleanup(mounts.DetachAll)
	return d
}

func open(t *testing.T, how func(int, string) (int64, error)) int64 {
	t.Helper()
	handle, err := how(mountID, "/f")
	if err != nil {
		t.Fatal(err)
	}
	return handle
}

func mustWrite(t *testing.T, streams *api.Handles, handle int64) {
	t.Helper()
	if status, err := streams.Write(handle, []byte("good")); status != api.TransferOK {
		t.Fatalf("write = %d, %v", status, err)
	}
}

func mustFailRead(t *testing.T, streams *api.Handles, handle int64) {
	t.Helper()
	if n, status, err := streams.Read(handle, make([]byte, 1)); n != 0 || status != api.TransferFailed {
		t.Errorf("a later read = %d bytes, %d, %v: the download was not failed", n, status, err)
	}
}
