package sftp

import (
	"errors"
	"io"
	"net"
	"testing"

	pkgsftp "github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"

	"github.com/antimatter-studios/go-networkfs/pkg/api"
)

// failingPut accepts every write, and reports closeErr when the file is closed,
// as a server does that only then finds the disk full.
type failingPut struct{ closeErr error }

func (p failingPut) Filewrite(*pkgsftp.Request) (io.WriterAt, error) { return putFile(p), nil }

type putFile struct{ closeErr error }

func (putFile) WriteAt(p []byte, _ int64) (int, error) { return len(p), nil }
func (f putFile) Close() error                         { return f.closeErr }

// startPutServer serves uploads whose close reports closeErr, for one client.
func startPutServer(t *testing.T, closeErr error) *testSFTP {
	t.Helper()
	cfg := &ssh.ServerConfig{NoClientAuth: true}
	cfg.PasswordCallback = func(ssh.ConnMetadata, []byte) (*ssh.Permissions, error) { return nil, nil }
	cfg.AddHostKey(generateHostKey(t))
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lis.Close() })
	go func() {
		conn, err := lis.Accept()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		_, chans, reqs, err := ssh.NewServerConn(conn, cfg)
		if err != nil {
			return
		}
		go ssh.DiscardRequests(reqs)
		for nc := range chans {
			ch, in, err := nc.Accept()
			if err != nil {
				return
			}
			go func() {
				for req := range in {
					_ = req.Reply(req.Type == "subsystem", nil)
				}
			}()
			handlers := pkgsftp.InMemHandler()
			handlers.FilePut = failingPut{closeErr}
			server := pkgsftp.NewRequestServer(ch, handlers)
			_ = server.Serve()
			_ = server.Close()
		}
	}()
	return &testSFTP{addr: lis.Addr().String(), rootDir: "/"}
}

// An upload the server refuses at close is not committed, however many of its
// writes were accepted.
func TestAnUploadRefusedAtCloseIsNotCommitted(t *testing.T) {
	for _, c := range []struct {
		name     string
		closeErr error
		want     int
	}{
		{"refused", errors.New("no space left"), api.TransferFailed},
		{"accepted", nil, api.TransferOK},
	} {
		t.Run(c.name, func(t *testing.T) {
			mounts := api.NewMountManager()
			mounts.Attach(1, mount(t, startPutServer(t, c.closeErr)))
			t.Cleanup(mounts.DetachAll)
			handles := api.NewHandles(mounts)
			handle, err := handles.OpenWrite(1, "f")
			if err != nil {
				t.Fatal(err)
			}
			if status, err := handles.Write(handle, []byte("data")); status != api.TransferOK {
				t.Fatalf("write = %d, %v", status, err)
			}
			if status, err := handles.Commit(handle); status != c.want {
				t.Errorf("commit = %d, %v, want %d", status, err, c.want)
			}
		})
	}
}
