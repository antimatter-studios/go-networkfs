package api

import (
	"context"
	"errors"
	"io"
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

// rangeTransferDriver serves a generated payload sequentially and through
// the RangeReader capability, and records the ranges requested.
type rangeTransferDriver struct {
	transferDriver
	size           int64
	err            error
	path           string
	offset, length int64
	calls          int
}

func (d *rangeTransferDriver) ReadAt(_ context.Context, path string, offset, length int64) ([]byte, error) {
	d.calls++
	d.path, d.offset, d.length = path, offset, length
	if d.err != nil {
		return nil, d.err
	}
	if offset >= d.size {
		return nil, io.EOF
	}
	n := min(length, d.size-offset)
	data := make([]byte, n)
	for i := range data {
		data[i] = payloadByte(offset + int64(i))
	}
	return data, nil
}

func rangeMounted(d Driver) (*MountManager, *Handles) {
	m := NewMountManager()
	m.Attach(1, d)
	return m, NewHandles(m)
}

// A random-access read of an open download does not move its sequential
// read position, and maps its statuses to the C statuses.
func TestTransferReadAtDoesNotMoveSequentialPosition(t *testing.T) {
	source := &generated{size: 100}
	d := &rangeTransferDriver{transferDriver: transferDriver{reader: source}, size: 100}
	_, handles := rangeMounted(d)
	h, err := handles.OpenRead(1, "/f")
	if err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 8)
	if n, status, err := handles.Read(h, buf); n != 8 || status != TransferOK || err != nil {
		t.Fatalf("sequential read = %d, %d, %v", n, status, err)
	}
	n, status, err := handles.ReadAt(h, 50, buf)
	if n != 8 || status != TransferOK || err != nil {
		t.Fatalf("ReadAt = %d, %d, %v", n, status, err)
	}
	for i, b := range buf {
		if b != payloadByte(50+int64(i)) {
			t.Errorf("ReadAt byte %d = %d, want %d", i, b, payloadByte(50+int64(i)))
		}
	}
	if d.calls != 1 || d.path != "/f" || d.offset != 50 || d.length != 8 {
		t.Errorf("driver saw calls=%d path=%q offset=%d length=%d", d.calls, d.path, d.offset, d.length)
	}
	if n, status, err := handles.Read(h, buf); n != 8 || status != TransferOK || err != nil {
		t.Fatalf("sequential read after ReadAt = %d, %d, %v", n, status, err)
	}
	for i, b := range buf {
		if b != payloadByte(8+int64(i)) {
			t.Errorf("sequential byte after ReadAt %d = %d, want %d", i, b, payloadByte(8+int64(i)))
		}
	}
	if n, status, err := handles.ReadAt(h, 100, buf); n != 0 || status != TransferEnd || err != nil {
		t.Errorf("ReadAt at end = %d, %d, %v", n, status, err)
	}
	if n, status, err := handles.ReadAt(h, 0, buf[:0]); n != 0 || status != TransferOK || err != nil {
		t.Errorf("empty ReadAt = %d, %d, %v", n, status, err)
	}
	if status, err := handles.Close(h); status != TransferOK || err != nil {
		t.Errorf("close = %d, %v", status, err)
	}
	if source.closed != 1 {
		t.Errorf("reader closed %d times", source.closed)
	}
}

func TestHandlesReadAtStatusMapping(t *testing.T) {
	boom := errors.New("range failed")
	cases := []struct {
		name       string
		driver     Driver
		offset     int64
		wantStatus int
		wantErr    error
	}{
		{
			name:       "unsupported driver",
			driver:     &transferDriver{reader: &generated{size: 10}},
			wantStatus: TransferUnsupported,
			wantErr:    ErrNotSupported,
		},
		{
			name: "driver failure",
			driver: &rangeTransferDriver{
				transferDriver: transferDriver{reader: &generated{size: 10}},
				size:           10,
				err:            boom,
			},
			wantStatus: TransferFailed,
			wantErr:    boom,
		},
		{
			name: "negative offset",
			driver: &rangeTransferDriver{
				transferDriver: transferDriver{reader: &generated{size: 10}},
				size:           10,
			},
			offset:     -1,
			wantStatus: TransferFailed,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, handles := rangeMounted(c.driver)
			h, err := handles.OpenRead(1, "/f")
			if err != nil {
				t.Fatal(err)
			}
			n, status, err := handles.ReadAt(h, c.offset, make([]byte, 4))
			if n != 0 || status != c.wantStatus || (c.wantErr != nil && !errors.Is(err, c.wantErr)) {
				t.Errorf("ReadAt = %d, %d, %v; want 0, %d, %v", n, status, err, c.wantStatus, c.wantErr)
			}
			if status, err := handles.Close(h); status != TransferOK || err != nil {
				t.Errorf("close = %d, %v", status, err)
			}
		})
	}

	// A closed handle is refused as a failed transfer.
	_, handles := rangeMounted(&transferDriver{reader: &generated{size: 10}})
	h, err := handles.OpenRead(1, "/f")
	if err != nil {
		t.Fatal(err)
	}
	if status, err := handles.Close(h); status != TransferOK || err != nil {
		t.Fatalf("close = %d, %v", status, err)
	}
	if n, status, err := handles.ReadAt(h, 0, make([]byte, 4)); n != 0 || status != TransferFailed || err == nil {
		t.Errorf("ReadAt after close = %d, %d, %v", n, status, err)
	}
}
