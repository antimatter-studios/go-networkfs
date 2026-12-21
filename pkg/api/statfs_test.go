package api

import (
	"context"
	"errors"
	"testing"
)

type statfsDriver struct {
	fakeDriver
	info  FSInfo
	err   error
	path  string
	calls int
}

func (d *statfsDriver) StatFS(ctx context.Context, path string) (FSInfo, error) {
	d.calls++
	d.path = path
	return d.info, d.err
}

var _ StatFSer = (*statfsDriver)(nil)

func TestStatFSCapabilityUnsupported(t *testing.T) {
	d := &fakeDriver{}
	if _, ok := any(d).(StatFSer); ok {
		t.Fatal("fakeDriver unexpectedly implements StatFSer")
	}
	if _, err := StatFS(context.Background(), d, "/"); !errors.Is(err, ErrNotSupported) {
		t.Fatalf("StatFS on unsupported driver = %v, want ErrNotSupported", err)
	}
}

func TestStatFSCapabilityDispatch(t *testing.T) {
	want := FSInfo{Total: 100, Free: 40, Used: 60, Available: 35}
	d := &statfsDriver{info: want}

	got, err := StatFS(context.Background(), d, "/dir")
	if err != nil {
		t.Fatalf("StatFS: %v", err)
	}
	if got != want {
		t.Errorf("StatFS = %+v, want %+v", got, want)
	}
	if d.calls != 1 || d.path != "/dir" {
		t.Errorf("StatFS calls = %d path = %q", d.calls, d.path)
	}
}
