package streamtest

import (
	"context"
	"errors"
	"io"
	"testing"

	"github.com/antimatter-studios/go-networkfs/pkg/api"
)

// rangeDriver is a driver with the RangeReader capability. It records the
// range requested and returns data or err.
type rangeDriver struct {
	driver
	data   []byte
	err    error
	path   string
	offset int64
	length int64
	calls  int
}

func (d *rangeDriver) ReadAt(_ context.Context, path string, offset, length int64) ([]byte, error) {
	d.calls++
	d.path, d.offset, d.length = path, offset, length
	if d.err != nil {
		return nil, d.err
	}
	return d.data, nil
}

func bytesEqual[B ~int8 | ~uint8](got []B, want string) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if byte(got[i]) != want[i] {
			return false
		}
	}
	return true
}

func attachRange(t *testing.T, mounts *api.MountManager) *rangeDriver {
	t.Helper()
	d := &rangeDriver{}
	mounts.Attach(mountID, d)
	t.Cleanup(mounts.DetachAll)
	return d
}

// ReadAt checks an archive's _read_at export against a fake RangeReader
// driver: offsets and lengths reach it, the bytes and statuses come back,
// and an unsupported driver reports TransferUnsupported.
func ReadAt[H ~int64, O ~int64, B ~int8 | ~uint8, E any, S ~uint64, R ~int32](
	t *testing.T, mounts *api.MountManager, streams *api.Handles,
	readAt func(H, O, *B, S, *S, **E) R, free func(*E),
) {
	t.Helper()
	t.Run("read_at reads the requested offset and length", func(t *testing.T) {
		d := attachRange(t, mounts)
		d.data = []byte("range")
		handle := open(t, streams.OpenRead)
		var buf [8]B
		var n S
		var err *E
		if rc := readAt(H(handle), O(7), &buf[0], S(5), &n, &err); int(rc) != api.TransferOK {
			t.Fatalf("read_at = %d, want %d", int(rc), api.TransferOK)
		}
		if err != nil {
			t.Fatalf("read_at wrote error %v", err)
		}
		if int(n) != 5 || !bytesEqual(buf[:5], "range") {
			t.Errorf("read_at returned %d bytes %v, want 5 range", int(n), buf[:5])
		}
		if d.calls != 1 || d.path != "/f" || d.offset != 7 || d.length != 5 {
			t.Errorf("driver saw calls=%d path=%q offset=%d length=%d", d.calls, d.path, d.offset, d.length)
		}
		if status, err := streams.Close(handle); status != api.TransferOK || err != nil {
			t.Errorf("close = %d, %v", status, err)
		}
	})

	t.Run("read_at at end of file maps to TransferEnd", func(t *testing.T) {
		d := attachRange(t, mounts)
		d.err = io.EOF
		handle := open(t, streams.OpenRead)
		var buf [4]B
		var n S = 99
		var err *E
		if rc := readAt(H(handle), O(100), &buf[0], S(4), &n, &err); int(rc) != api.TransferEnd {
			t.Fatalf("read_at = %d, want %d", int(rc), api.TransferEnd)
		}
		if int(n) != 0 || err != nil {
			t.Errorf("read_at at end returned %d bytes, error %v", int(n), err)
		}
		if d.calls != 1 || d.offset != 100 || d.length != 4 {
			t.Errorf("driver saw calls=%d offset=%d length=%d", d.calls, d.offset, d.length)
		}
		_, _ = streams.Close(handle)
	})

	t.Run("read_at failure maps to TransferFailed", func(t *testing.T) {
		d := attachRange(t, mounts)
		d.err = errors.New("range failed")
		handle := open(t, streams.OpenRead)
		var buf [1]B
		var n S
		var err *E
		if rc := readAt(H(handle), O(0), &buf[0], S(1), &n, &err); int(rc) != api.TransferFailed {
			t.Fatalf("read_at = %d, want %d", int(rc), api.TransferFailed)
		}
		if int(n) != 0 || err == nil {
			t.Errorf("read_at failure returned %d bytes, error %v", int(n), err)
		}
		free(err)
		_, _ = streams.Close(handle)
	})

	t.Run("read_at on a driver without the capability maps to TransferUnsupported", func(t *testing.T) {
		attach(t, mounts)
		handle := open(t, streams.OpenRead)
		var buf [1]B
		var n S = 99
		var err *E
		if rc := readAt(H(handle), O(0), &buf[0], S(1), &n, &err); int(rc) != api.TransferUnsupported {
			t.Fatalf("read_at = %d, want %d", int(rc), api.TransferUnsupported)
		}
		if int(n) != 0 || err == nil {
			t.Errorf("unsupported read_at returned %d bytes, error %v", int(n), err)
		}
		free(err)
		_, _ = streams.Close(handle)
	})

	t.Run("read_at rejects an invalid buffer or negative offset", func(t *testing.T) {
		d := attachRange(t, mounts)
		d.data = []byte("x")
		handle := open(t, streams.OpenRead)
		var buf [1]B
		var n S
		var err *E
		if rc := readAt(H(handle), O(0), nil, S(4), &n, &err); int(rc) != api.TransferFailed || int(n) != 0 || err == nil {
			t.Fatalf("read_at with a missing buffer = %d, %d bytes, error %v", int(rc), int(n), err)
		}
		free(err)
		err = nil
		if rc := readAt(H(handle), O(0), &buf[0], S(1)<<63, &n, &err); int(rc) != api.TransferFailed || int(n) != 0 || err == nil {
			t.Fatalf("read_at with an oversized length = %d, %d bytes, error %v", int(rc), int(n), err)
		}
		free(err)
		err = nil
		if rc := readAt(H(handle), O(0), &buf[0], S(1), nil, &err); int(rc) != api.TransferFailed || err == nil {
			t.Fatalf("read_at without a length pointer = %d, error %v", int(rc), err)
		}
		free(err)
		err = nil
		if rc := readAt(H(handle), O(-1), &buf[0], S(1), &n, &err); int(rc) != api.TransferFailed || int(n) != 0 || err == nil {
			t.Fatalf("read_at with a negative offset = %d, %d bytes, error %v", int(rc), int(n), err)
		}
		free(err)
		if d.calls != 0 {
			t.Errorf("invalid read_at reached the driver %d times", d.calls)
		}
		err = nil
		if rc := readAt(H(handle), O(0), &buf[0], S(1), &n, &err); int(rc) != api.TransferOK || int(n) != 1 {
			t.Fatalf("read_at after invalid arguments = %d, %d bytes, error %v", int(rc), int(n), err)
		}
		if status, err := streams.Close(handle); status != api.TransferOK || err != nil {
			t.Errorf("close = %d, %v", status, err)
		}
	})
}
