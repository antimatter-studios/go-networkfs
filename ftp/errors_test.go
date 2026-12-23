package ftp

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/antimatter-studios/go-networkfs/pkg/api"
	"github.com/antimatter-studios/goftp"
)

// mountWithFile mounts a server holding /file and /dir/inside.
func mountWithFile(t *testing.T) *FTPDriver {
	t.Helper()
	ft := startFTPServer(t)
	if err := os.Mkdir(filepath.Join(ft.rootDir, "dir"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"file", "dir/inside"} {
		if err := os.WriteFile(filepath.Join(ft.rootDir, name), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return mount(t, ft)
}

func listDirFunc(d *FTPDriver, path string) error {
	return d.ListDirFunc(context.Background(), path, func(api.FileInfo) error { return nil })
}

func TestIntegrationMissingPathIsNotFound(t *testing.T) {
	d := mountWithFile(t)
	ctx := context.Background()
	for name, call := range map[string]func(path string) error{
		"Stat":        func(path string) error { _, err := d.Stat(ctx, path); return err },
		"ListDir":     func(path string) error { _, err := d.ListDir(ctx, path); return err },
		"ListDirFunc": func(path string) error { return listDirFunc(d, path) },
		"OpenFile":    func(path string) error { _, err := d.OpenFile(ctx, path); return err },
		"ReadAt":      func(path string) error { _, err := d.ReadAt(ctx, path, 0, 1); return err },
		"Remove":      func(path string) error { return d.Remove(ctx, path) },
		"Rename":      func(path string) error { return d.Rename(ctx, path, "/new") },
	} {
		for _, path := range []string{"/nope", "/dir/nope", "/no/such/parent"} {
			t.Run(name+path, func(t *testing.T) {
				err := call(path)
				if !errors.Is(err, api.ErrNotFound) {
					t.Errorf("error %v (%T) does not match api.ErrNotFound", err, err)
				}
				// ListDirFunc sends its command itself, so the reply it
				// carries is this package's own.
				var library goftp.Error
				var reply *replyError
				if !errors.As(err, &library) && !errors.As(err, &reply) {
					t.Errorf("error %v (%T) no longer carries the server's reply", err, err)
				}
			})
		}
	}
}

// 550 is also the reply to a request the server refuses for a path that is
// there.
func TestIntegrationRefusalForAnExistingPathIsNotNotFound(t *testing.T) {
	d := mountWithFile(t)
	ctx := context.Background()
	for name, call := range map[string]func() error{
		"OpenFile of a directory": func() error { _, err := d.OpenFile(ctx, "/dir"); return err },
		"Mkdir over a file":       func() error { return d.Mkdir(ctx, "/file") },
	} {
		t.Run(name, func(t *testing.T) {
			if err := call(); err == nil || errors.Is(err, api.ErrNotFound) {
				t.Errorf("error = %v, want one that is not api.ErrNotFound", err)
			}
		})
	}
}
