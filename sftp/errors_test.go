package sftp

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/antimatter-studios/go-networkfs/pkg/api"
	pkgsftp "github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

// requireNotFound checks for api.ErrNotFound with the library's own error,
// os.ErrNotExist, still in reach.
func requireNotFound(t *testing.T, err error) {
	t.Helper()
	if !errors.Is(err, api.ErrNotFound) {
		t.Errorf("error %v (%T) does not match api.ErrNotFound", err, err)
	}
	if !errors.Is(err, os.ErrNotExist) {
		t.Errorf("error %v (%T) no longer matches os.ErrNotExist", err, err)
	}
}

func TestIntegrationMissingPathIsNotFound(t *testing.T) {
	d := mount(t, startSFTPServer(t))
	ctx := context.Background()
	for name, call := range map[string]func() error{
		"Stat":              func() error { _, err := d.Stat(ctx, "/nope"); return err },
		"ListDir":           func() error { _, err := d.ListDir(ctx, "/nope"); return err },
		"ListDirFunc":       func() error { _, err := streamed(t, d, "/nope"); return err },
		"OpenFile":          func() error { _, err := d.OpenFile(ctx, "/nope"); return err },
		"ReadAt":            func() error { _, err := d.ReadAt(ctx, "/nope", 0, 1); return err },
		"CreateFile parent": func() error { _, err := d.CreateFile(ctx, "/no/such"); return err },
		"Mkdir parent":      func() error { return d.Mkdir(ctx, "/no/such") },
		"Remove":            func() error { return d.Remove(ctx, "/nope") },
		"Rename":            func() error { return d.Rename(ctx, "/nope", "/new") },
		"RenameOver":        func() error { return d.RenameOver(ctx, "/nope", "/new") },
		"Readlink":          func() error { _, err := d.Readlink(ctx, "/nope"); return err },
	} {
		t.Run(name, func(t *testing.T) { requireNotFound(t, call()) })
	}
}

func TestIntegrationRenameIntoAMissingDirectoryIsNotFound(t *testing.T) {
	srv := startSFTPServer(t)
	if err := os.WriteFile(filepath.Join(srv.rootDir, "file"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	requireNotFound(t, mount(t, srv).Rename(context.Background(), "/file", "/no/such"))
}

// notADirectory answers as OpenSSH does for ENOTDIR: listing or removing a
// file as a directory is SSH_FX_NO_SUCH_FILE, although the file is there.
type notADirectory struct{}

func (notADirectory) Filelist(r *pkgsftp.Request) (pkgsftp.ListerAt, error) {
	if r.Method == "Stat" {
		return listed{generatedFile{name: "file"}}, nil
	}
	return nil, pkgsftp.ErrSSHFxNoSuchFile
}

func (notADirectory) Filecmd(r *pkgsftp.Request) error {
	if r.Method == "Rmdir" {
		return pkgsftp.ErrSSHFxNoSuchFile
	}
	return pkgsftp.ErrSSHFxPermissionDenied
}

func TestIntegrationExistingFileIsNotNotFound(t *testing.T) {
	srv := startSubsystem(t, func(ch ssh.Channel) {
		handlers := pkgsftp.InMemHandler()
		handlers.FileList = notADirectory{}
		handlers.FileCmd = notADirectory{}
		server := pkgsftp.NewRequestServer(ch, handlers)
		if err := server.Serve(); err != nil && !errors.Is(err, io.EOF) {
			t.Logf("sftp server exit: %v", err)
		}
		_ = server.Close()
	})
	d := mount(t, srv)
	ctx := context.Background()
	for name, call := range map[string]func() error{
		"ListDir":     func() error { _, err := d.ListDir(ctx, "/file"); return err },
		"ListDirFunc": func() error { _, err := streamed(t, d, "/file"); return err },
		"Remove":      func() error { return d.Remove(ctx, "/file") },
	} {
		t.Run(name, func(t *testing.T) {
			if err := call(); err == nil || errors.Is(err, api.ErrNotFound) {
				t.Errorf("error = %v, want one that is not api.ErrNotFound", err)
			}
		})
	}
}
