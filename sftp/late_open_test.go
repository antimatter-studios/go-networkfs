package sftp

import (
	"bytes"
	"context"
	"errors"
	"io"
	"testing"
	"time"

	pkgsftp "github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

// lateFiles answers an open only when told to, and reports the handle closed.
type lateFiles struct{ asked, answer, closed chan struct{} }

func (f lateFiles) Fileread(*pkgsftp.Request) (io.ReaderAt, error)  { return f.open() }
func (f lateFiles) Filewrite(*pkgsftp.Request) (io.WriterAt, error) { return f.open() }

func (f lateFiles) open() (*lateFile, error) {
	close(f.asked)
	<-f.answer
	return &lateFile{Reader: bytes.NewReader(nil), closed: f.closed}, nil
}

type lateFile struct {
	*bytes.Reader
	closed chan struct{}
}

func (f *lateFile) WriteAt(p []byte, _ int64) (int, error) { return len(p), nil }
func (f *lateFile) Close() error                           { close(f.closed); return nil }

// A file the server opens after the caller's context has ended is closed, and
// an unmounted mount it was the last user of then ends its connection.
func TestAFileOpenedAfterItsContextEndedLetsGoOfTheMount(t *testing.T) {
	for name, open := range map[string]func(*SFTPDriver, context.Context) error{
		"OpenFile":   func(d *SFTPDriver, ctx context.Context) error { _, err := d.OpenFile(ctx, "file"); return err },
		"CreateFile": func(d *SFTPDriver, ctx context.Context) error { _, err := d.CreateFile(ctx, "file"); return err },
	} {
		t.Run(name, func(t *testing.T) {
			files := lateFiles{make(chan struct{}), make(chan struct{}), make(chan struct{})}
			disconnected := make(chan struct{})
			d := mount(t, startSubsystem(t, func(ch ssh.Channel) {
				defer close(disconnected)
				server := pkgsftp.NewRequestServer(ch, pkgsftp.Handlers{FileGet: files, FilePut: files})
				_ = server.Serve()
			}))

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			returned := make(chan error, 1)
			go func() { returned <- open(d, ctx) }()
			<-files.asked
			cancel()
			if err := <-returned; !errors.Is(err, context.Canceled) {
				t.Fatalf("%s = %v, want context.Canceled", name, err)
			}
			if err := d.Unmount(context.Background()); err != nil {
				t.Fatal(err)
			}
			close(files.answer)
			for what, ended := range map[string]chan struct{}{
				"remote handle": files.closed, "connection of the unmounted mount": disconnected,
			} {
				select {
				case <-ended:
				case <-time.After(5 * time.Second):
					t.Errorf("the %s is still open", what)
				}
			}
		})
	}
}
