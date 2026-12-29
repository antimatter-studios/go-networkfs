//go:build smb_integration

package smb

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/antimatter-studios/go-networkfs/pkg/api"
)

// Remove is covered with its own rules by #265.
func TestIntegrationMissingPathIsNotFound(t *testing.T) {
	d := mountIntegration(t)
	ctx := context.Background()
	missing := uniquePath(t)
	for name, call := range map[string]func(path string) error{
		"Stat":    func(path string) error { _, err := d.Stat(ctx, path); return err },
		"ListDir": func(path string) error { _, err := d.ListDir(ctx, path); return err },
		"ListDirFunc": func(path string) error {
			return d.ListDirFunc(ctx, path, func(api.FileInfo) error { return nil })
		},
		"OpenFile":          func(path string) error { _, err := d.OpenFile(ctx, path); return err },
		"ReadAt":            func(path string) error { _, err := d.ReadAt(ctx, path, 0, 1); return err },
		"Rename":            func(path string) error { return d.Rename(ctx, path, missing+"-new") },
		"CreateFile parent": func(path string) error { _, err := d.CreateFile(ctx, path+"/child"); return err },
		"Mkdir parent":      func(path string) error { return d.Mkdir(ctx, path+"/child") },
	} {
		for _, path := range []string{missing, missing + "/no/such/parent"} {
			t.Run(name, func(t *testing.T) {
				err := call(path)
				if !errors.Is(err, api.ErrNotFound) {
					t.Errorf("%q: error %v (%T) does not match api.ErrNotFound", path, err, err)
				}
				// The library reports the server's status as os.ErrNotExist
				// inside an *os.PathError or *os.LinkError.
				if !errors.Is(err, os.ErrNotExist) {
					t.Errorf("%q: error %v (%T) no longer matches os.ErrNotExist", path, err, err)
				}
			})
		}
	}
}

func TestIntegrationListDirOfAFileIsNotNotFound(t *testing.T) {
	d := mountIntegration(t)
	ctx := context.Background()
	path := uniquePath(t) + ".txt"
	w, err := d.CreateFile(ctx, path)
	if err != nil {
		t.Fatalf("CreateFile: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	t.Cleanup(func() { _ = d.Remove(ctx, path) })
	if _, err := d.ListDir(ctx, path); err == nil || errors.Is(err, api.ErrNotFound) {
		t.Errorf("ListDir of a file = %v, want an error that is not api.ErrNotFound", err)
	}
}
