package api

import (
	"context"
	"errors"
	"testing"
)

type symlinkDriver struct {
	fakeDriver
	readTarget   string
	readErr      error
	readPath     string
	symlinkTo    string
	symlinkPath  string
	symlinkErr   error
	readCalls    int
	symlinkCalls int
}

func (d *symlinkDriver) Readlink(ctx context.Context, path string) (string, error) {
	d.readCalls++
	d.readPath = path
	return d.readTarget, d.readErr
}

func (d *symlinkDriver) Symlink(ctx context.Context, target, linkPath string) error {
	d.symlinkCalls++
	d.symlinkTo = target
	d.symlinkPath = linkPath
	return d.symlinkErr
}

var (
	_ Readlinker = (*symlinkDriver)(nil)
	_ Symlinker  = (*symlinkDriver)(nil)
)

func TestSymlinkCapabilitiesUnsupported(t *testing.T) {
	d := &fakeDriver{}
	if _, err := Readlink(context.Background(), d, "/link"); !errors.Is(err, ErrNotSupported) {
		t.Fatalf("Readlink on unsupported driver = %v, want ErrNotSupported", err)
	}
	if err := Symlink(context.Background(), d, "target", "/link"); !errors.Is(err, ErrNotSupported) {
		t.Fatalf("Symlink on unsupported driver = %v, want ErrNotSupported", err)
	}
}

func TestSymlinkCapabilitiesDispatch(t *testing.T) {
	d := &symlinkDriver{readTarget: "target.txt"}

	target, err := Readlink(context.Background(), d, "/link")
	if err != nil {
		t.Fatalf("Readlink: %v", err)
	}
	if target != "target.txt" {
		t.Errorf("Readlink = %q, want target.txt", target)
	}
	if d.readCalls != 1 || d.readPath != "/link" {
		t.Errorf("Readlink calls = %d path = %q", d.readCalls, d.readPath)
	}

	if err := Symlink(context.Background(), d, "target.txt", "/new-link"); err != nil {
		t.Fatalf("Symlink: %v", err)
	}
	if d.symlinkCalls != 1 || d.symlinkTo != "target.txt" || d.symlinkPath != "/new-link" {
		t.Errorf("Symlink calls = %d target = %q path = %q",
			d.symlinkCalls, d.symlinkTo, d.symlinkPath)
	}
}
