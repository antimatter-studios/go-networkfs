package api

import (
	"context"
	"errors"
	"testing"
)

type readAtDriver struct {
	fakeDriver
	data   []byte
	err    error
	path   string
	offset int64
	length int64
	calls  int
}

func (d *readAtDriver) ReadAt(ctx context.Context, path string, offset, length int64) ([]byte, error) {
	d.calls++
	d.path, d.offset, d.length = path, offset, length
	return d.data, d.err
}

var _ RangeReader = (*readAtDriver)(nil)

func TestReadAtCapabilityUnsupported(t *testing.T) {
	d := &fakeDriver{}
	if _, err := ReadAt(context.Background(), d, "/f", 0, 10); !errors.Is(err, ErrNotSupported) {
		t.Fatalf("ReadAt on unsupported driver = %v, want ErrNotSupported", err)
	}
}

func TestReadAtCapabilityDispatch(t *testing.T) {
	d := &readAtDriver{data: []byte("range")}
	got, err := ReadAt(context.Background(), d, "/dir/f", 7, 5)
	if err != nil {
		t.Fatalf("ReadAt: %v", err)
	}
	if string(got) != "range" {
		t.Errorf("ReadAt = %q, want range", got)
	}
	if d.calls != 1 || d.path != "/dir/f" || d.offset != 7 || d.length != 5 {
		t.Errorf("ReadAt calls=%d path=%q offset=%d length=%d", d.calls, d.path, d.offset, d.length)
	}
}

func TestReadAtRejectsNegativeRange(t *testing.T) {
	d := &readAtDriver{data: []byte("x")}
	if _, err := ReadAt(context.Background(), d, "/f", -1, 1); err == nil {
		t.Error("ReadAt with negative offset succeeded")
	}
	if _, err := ReadAt(context.Background(), d, "/f", 0, -1); err == nil {
		t.Error("ReadAt with negative length succeeded")
	}
	if d.calls != 0 {
		t.Errorf("invalid ReadAt reached the driver %d times", d.calls)
	}
}
