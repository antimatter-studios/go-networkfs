package api

import (
	"context"
	"errors"
	"fmt"
	"testing"
)

type renameOverDriver struct {
	fakeDriver
	calls []string
	err   error
}

func (d *renameOverDriver) RenameOver(ctx context.Context, oldPath, newPath string) error {
	d.calls = append(d.calls, "rename-over "+oldPath+" "+newPath)
	return d.err
}

var _ RenameOverer = (*renameOverDriver)(nil)

func TestRenameOverCapabilityUnsupported(t *testing.T) {
	d := &fakeDriver{}
	if _, ok := any(d).(RenameOverer); ok {
		t.Fatal("fakeDriver unexpectedly implements RenameOverer")
	}
	if err := RenameOver(context.Background(), d, "/old", "/new"); !errors.Is(err, ErrNotSupported) {
		t.Fatalf("RenameOver on unsupported driver = %v, want ErrNotSupported", err)
	}
}

func TestRenameOverCapabilityDispatch(t *testing.T) {
	d := &renameOverDriver{}
	if err := RenameOver(context.Background(), d, "/old", "/new"); err != nil {
		t.Fatalf("RenameOver: %v", err)
	}
	if len(d.calls) != 1 || d.calls[0] != "rename-over /old /new" {
		t.Errorf("calls = %q; want [rename-over /old /new]", d.calls)
	}
}

func TestRenameOverCapabilityKeepsErrors(t *testing.T) {
	d := &renameOverDriver{err: fmt.Errorf("%w: permission denied", ErrPermissionDenied)}
	if err := RenameOver(context.Background(), d, "/old", "/new"); !errors.Is(err, ErrPermissionDenied) {
		t.Fatalf("RenameOver = %v, want ErrPermissionDenied", err)
	}
}
