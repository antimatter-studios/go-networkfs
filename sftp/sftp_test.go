package sftp

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/antimatter-studios/go-networkfs/pkg/api"
	pkgsftp "github.com/pkg/sftp"
)

// --- unit tests ----------------------------------------------------------

var (
	_ api.Readlinker = (*SFTPDriver)(nil)
	_ api.Symlinker  = (*SFTPDriver)(nil)
	_ api.StatFSer   = (*SFTPDriver)(nil)
)

func TestName(t *testing.T) {
	d := &SFTPDriver{}
	if got := d.Name(); got != "sftp" {
		t.Fatalf("Name() = %q, want %q", got, "sftp")
	}
}

func TestRegisteredInGlobalRegistry(t *testing.T) {
	d, ok := api.GetDriver(DriverTypeID)
	if !ok {
		t.Fatalf("driver type %d not registered", DriverTypeID)
	}
	if d.Name() != "sftp" {
		t.Fatalf("registry returned %q, want %q", d.Name(), "sftp")
	}
	if _, ok := d.(*SFTPDriver); !ok {
		t.Fatalf("registry returned unexpected concrete type %T", d)
	}
}

func TestNotConnectedOperations(t *testing.T) {
	d := &SFTPDriver{}
	if _, err := d.Stat(context.Background(), "/"); err != api.ErrNotConnected {
		t.Errorf("Stat: got %v, want ErrNotConnected", err)
	}
	if _, err := d.ListDir(context.Background(), "/"); err != api.ErrNotConnected {
		t.Errorf("ListDir: got %v, want ErrNotConnected", err)
	}
	if _, err := d.OpenFile(context.Background(), "/x"); err != api.ErrNotConnected {
		t.Errorf("OpenFile: got %v, want ErrNotConnected", err)
	}
	if _, err := d.CreateFile(context.Background(), "/x"); err != api.ErrNotConnected {
		t.Errorf("CreateFile: got %v, want ErrNotConnected", err)
	}
	if err := d.Mkdir(context.Background(), "/x"); err != api.ErrNotConnected {
		t.Errorf("Mkdir: got %v, want ErrNotConnected", err)
	}
	if err := d.Remove(context.Background(), "/x"); err != api.ErrNotConnected {
		t.Errorf("Remove: got %v, want ErrNotConnected", err)
	}
	if err := d.Rename(context.Background(), "/a", "/b"); err != api.ErrNotConnected {
		t.Errorf("Rename: got %v, want ErrNotConnected", err)
	}
	if _, err := d.Readlink(context.Background(), "/link"); err != api.ErrNotConnected {
		t.Errorf("Readlink: got %v, want ErrNotConnected", err)
	}
	if err := d.Symlink(context.Background(), "target", "/link"); err != api.ErrNotConnected {
		t.Errorf("Symlink: got %v, want ErrNotConnected", err)
	}
	if _, err := d.StatFS(context.Background(), "/"); err != api.ErrNotConnected {
		t.Errorf("StatFS: got %v, want ErrNotConnected", err)
	}
	if _, ok := any(d).(api.Checksumer); ok {
		t.Error("SFTPDriver unexpectedly implements api.Checksumer")
	}
	if _, err := api.Checksum(context.Background(), d, "/x", "SHA-256"); !errors.Is(err, api.ErrNotSupported) {
		t.Errorf("Checksum on SFTP = %v, want ErrNotSupported", err)
	}
}

func TestMountValidationMissingHost(t *testing.T) {
	d := &SFTPDriver{}
	if err := d.Mount(context.Background(), map[string]string{}); err == nil {
		t.Fatal("expected error for missing host")
	}
}

func TestMountValidationInvalidPort(t *testing.T) {
	d := &SFTPDriver{}
	err := d.Mount(context.Background(), map[string]string{
		"host": "127.0.0.1",
		"user": "x",
		"port": "not-a-number",
		"pass": "x",
	})
	if err == nil {
		t.Fatal("expected error for invalid port")
	}
}

func TestMountValidationMissingUser(t *testing.T) {
	// Upstream validates user at connect() time, not Mount()-arg parse.
	// With no user and no reachable server it must still error.
	d := &SFTPDriver{}
	err := d.Mount(context.Background(), map[string]string{
		"host": "127.0.0.1",
		"port": "1", // unlikely to be listening
		"pass": "x",
	})
	if err == nil {
		_ = d.Unmount(context.Background())
		t.Fatal("expected error for missing user")
	}
}

// --- integration tests against an embedded SSH + SFTP server -------------

type testSFTP struct {
	addr    string
	rootDir string
}

func startSFTPServer(tb testing.TB) *testSFTP {
	tb.Helper()
	dir := tb.TempDir()

	hostKey := generateHostKey(tb)

	cfg := &ssh.ServerConfig{
		PasswordCallback: func(c ssh.ConnMetadata, pass []byte) (*ssh.Permissions, error) {
			if c.User() == "test" && string(pass) == "test" {
				return nil, nil
			}
			return nil, fmt.Errorf("bad creds")
		},
	}
	cfg.AddHostKey(hostKey)

	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		tb.Fatalf("listen: %v", err)
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			conn, err := lis.Accept()
			if err != nil {
				return
			}
			go serveSFTP(tb, conn, cfg)
		}
	}()

	tb.Cleanup(func() {
		_ = lis.Close()
		<-done
	})

	return &testSFTP{
		addr:    lis.Addr().String(),
		rootDir: dir,
	}
}

func serveSFTP(tb testing.TB, nConn net.Conn, cfg *ssh.ServerConfig) {
	defer nConn.Close()
	_, chans, reqs, err := ssh.NewServerConn(nConn, cfg)
	if err != nil {
		return
	}
	go ssh.DiscardRequests(reqs)

	for nc := range chans {
		if nc.ChannelType() != "session" {
			_ = nc.Reject(ssh.UnknownChannelType, "unknown channel type")
			continue
		}
		ch, requests, err := nc.Accept()
		if err != nil {
			return
		}
		go func(in <-chan *ssh.Request) {
			for req := range in {
				ok := req.Type == "subsystem" && len(req.Payload) > 4 && string(req.Payload[4:]) == "sftp"
				_ = req.Reply(ok, nil)
			}
		}(requests)

		// Channels are served side by side: listings have one of their own.
		go func() {
			server, err := pkgsftp.NewServer(ch)
			if err != nil {
				return
			}
			if err := server.Serve(); err != nil && err != io.EOF {
				tb.Logf("sftp server exit: %v", err)
			}
			_ = server.Close()
		}()
	}
}

func generateHostKey(tb testing.TB) ssh.Signer {
	tb.Helper()
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		tb.Fatalf("rsa: %v", err)
	}
	signer, err := ssh.NewSignerFromKey(k)
	if err != nil {
		tb.Fatalf("signer: %v", err)
	}
	return signer
}

func mount(tb testing.TB, srv *testSFTP) *SFTPDriver {
	tb.Helper()
	host, port, err := net.SplitHostPort(srv.addr)
	if err != nil {
		tb.Fatalf("split: %v", err)
	}
	d := &SFTPDriver{}
	cfg := map[string]string{
		"host":              host,
		"port":              port,
		"user":              "test",
		"pass":              "test",
		"root":              srv.rootDir,
		"insecure_host_key": "true",
	}
	if err := d.Mount(context.Background(), cfg); err != nil {
		tb.Fatalf("mount: %v", err)
	}
	tb.Cleanup(func() { _ = d.Unmount(context.Background()) })
	return d
}

func TestIntegrationListEmpty(t *testing.T) {
	srv := startSFTPServer(t)
	d := mount(t, srv)
	entries, err := d.ListDir(context.Background(), "/")
	if err != nil {
		t.Fatalf("ListDir: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("expected empty dir, got %d entries", len(entries))
	}
}

func TestIntegrationCreateReadStatRemove(t *testing.T) {
	srv := startSFTPServer(t)
	d := mount(t, srv)

	w, err := d.CreateFile(context.Background(), "/hello.txt")
	if err != nil {
		t.Fatalf("CreateFile: %v", err)
	}
	if _, err := io.WriteString(w, "hello, sftp"); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	if _, err := os.Stat(filepath.Join(srv.rootDir, "hello.txt")); err != nil {
		t.Fatalf("backing file: %v", err)
	}

	fi, err := d.Stat(context.Background(), "/hello.txt")
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	if fi.IsDir {
		t.Error("file reported as dir")
	}
	if fi.Size != int64(len("hello, sftp")) {
		t.Errorf("size = %d", fi.Size)
	}

	r, err := d.OpenFile(context.Background(), "/hello.txt")
	if err != nil {
		t.Fatalf("OpenFile: %v", err)
	}
	data, err := io.ReadAll(r)
	r.Close()
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if string(data) != "hello, sftp" {
		t.Fatalf("got %q", data)
	}

	if err := d.Remove(context.Background(), "/hello.txt"); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	if _, err := os.Stat(filepath.Join(srv.rootDir, "hello.txt")); !os.IsNotExist(err) {
		t.Errorf("file still exists: %v", err)
	}
}

func TestIntegrationMkdirRenameStatDir(t *testing.T) {
	srv := startSFTPServer(t)
	d := mount(t, srv)

	if err := d.Mkdir(context.Background(), "/sub"); err != nil {
		t.Fatalf("Mkdir: %v", err)
	}
	fi, err := os.Stat(filepath.Join(srv.rootDir, "sub"))
	if err != nil || !fi.IsDir() {
		t.Fatalf("backing dir: %v", err)
	}

	w, err := d.CreateFile(context.Background(), "/sub/a.txt")
	if err != nil {
		t.Fatalf("CreateFile: %v", err)
	}
	if _, err := io.WriteString(w, "x"); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	if err := d.Rename(context.Background(), "/sub/a.txt", "/sub/b.txt"); err != nil {
		t.Fatalf("Rename: %v", err)
	}
	if _, err := os.Stat(filepath.Join(srv.rootDir, "sub", "b.txt")); err != nil {
		t.Fatalf("renamed missing: %v", err)
	}

	di, err := d.Stat(context.Background(), "/sub")
	if err != nil {
		t.Fatalf("Stat dir: %v", err)
	}
	if !di.IsDir {
		t.Error("directory classified as file")
	}

	// And a file Stat for contrast.
	fiDrv, err := d.Stat(context.Background(), "/sub/b.txt")
	if err != nil {
		t.Fatalf("Stat file: %v", err)
	}
	if fiDrv.IsDir {
		t.Error("file classified as dir")
	}

	if err := d.Remove(context.Background(), "/sub/b.txt"); err != nil {
		t.Fatalf("remove file: %v", err)
	}
	if err := d.Remove(context.Background(), "/sub"); err != nil {
		t.Fatalf("remove dir: %v", err)
	}
}

// Remove of a directory deletes the directory and everything below it.
func TestRemoveDeletesADirectoryTree(t *testing.T) {
	srv := startSFTPServer(t)
	d := mount(t, srv)

	for _, dir := range []string{"/tree", "/tree/sub"} {
		if err := d.Mkdir(context.Background(), dir); err != nil {
			t.Fatalf("Mkdir(%q): %v", dir, err)
		}
	}
	for path, body := range map[string]string{"/tree/a.txt": "a", "/tree/sub/b.txt": "b"} {
		w, err := d.CreateFile(context.Background(), path)
		if err != nil {
			t.Fatalf("CreateFile(%q): %v", path, err)
		}
		if _, err := io.WriteString(w, body); err != nil {
			t.Fatalf("write %q: %v", path, err)
		}
		if err := w.Close(); err != nil {
			t.Fatalf("close %q: %v", path, err)
		}
	}

	if err := d.Remove(context.Background(), "/tree"); err != nil {
		t.Fatalf("Remove(/tree): %v", err)
	}
	if _, err := os.Stat(filepath.Join(srv.rootDir, "tree")); !os.IsNotExist(err) {
		t.Errorf("the directory tree is still there: %v", err)
	}
}

func TestIntegrationStatMissing(t *testing.T) {
	srv := startSFTPServer(t)
	d := mount(t, srv)
	if _, err := d.Stat(context.Background(), "/nope-not-here.txt"); err == nil {
		t.Fatal("expected error for missing file")
	}
}

func TestIntegrationWrongPassword(t *testing.T) {
	srv := startSFTPServer(t)
	host, port, _ := net.SplitHostPort(srv.addr)
	d := &SFTPDriver{}
	err := d.Mount(context.Background(), map[string]string{
		"host": host,
		"port": port,
		"user": "test",
		"pass": "wrong",
	})
	if err == nil {
		_ = d.Unmount(context.Background())
		t.Fatal("wrong password should fail")
	}
}

// TestIntegrationStatsCounted runs ListDir against the embedded SSH +
// SFTP server and confirms the per-mount byte counters were incremented
// in both directions. We count *encrypted* bytes (the conn is wrapped
// before SSH negotiation), so SSH version banner + key-exchange traffic
// alone guarantees non-zero counters even before any SFTP op.
func TestIntegrationStatsCounted(t *testing.T) {
	srv := startSFTPServer(t)
	d := mount(t, srv)

	if _, err := d.ListDir(context.Background(), "/"); err != nil {
		t.Fatalf("ListDir: %v", err)
	}

	stats := d.Stats()
	if stats == nil {
		t.Fatal("Stats() returned nil")
	}
	br, bw, opsR, opsW := stats.Snapshot()
	if br == 0 {
		t.Errorf("BytesRead = 0, want > 0")
	}
	if bw == 0 {
		t.Errorf("BytesWritten = 0, want > 0")
	}
	if opsR == 0 {
		t.Errorf("OpsRead = 0, want > 0")
	}
	if opsW == 0 {
		t.Errorf("OpsWritten = 0, want > 0")
	}
}

func TestIntegrationStreamingWrite(t *testing.T) {
	srv := startSFTPServer(t)
	d := mount(t, srv)

	w, err := d.CreateFile(context.Background(), "/stream.bin")
	if err != nil {
		t.Fatalf("CreateFile: %v", err)
	}
	chunk := make([]byte, 1024)
	for i := range chunk {
		chunk[i] = byte(i)
	}
	total := 128 * 1024
	for written := 0; written < total; written += len(chunk) {
		if _, err := w.Write(chunk); err != nil {
			t.Fatalf("write at %d: %v", written, err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	r, err := d.OpenFile(context.Background(), "/stream.bin")
	if err != nil {
		t.Fatalf("OpenFile: %v", err)
	}
	got, err := io.ReadAll(r)
	r.Close()
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if len(got) != total {
		t.Fatalf("got %d bytes, want %d", len(got), total)
	}
}

func TestIntegrationSymlink(t *testing.T) {
	srv := startSFTPServer(t)
	d := mount(t, srv)

	if err := os.WriteFile(filepath.Join(srv.rootDir, "target.txt"), []byte("linked"), 0o644); err != nil {
		t.Fatalf("write target: %v", err)
	}
	if err := d.Symlink(context.Background(), "target.txt", "/link"); err != nil {
		t.Fatalf("Symlink: %v", err)
	}

	// The OS reads the link independently of the driver.
	backing, err := os.Readlink(filepath.Join(srv.rootDir, "link"))
	if err != nil {
		t.Fatalf("backing symlink: %v", err)
	}
	if backing != "target.txt" {
		t.Errorf("backing symlink target = %q, want target.txt", backing)
	}

	target, err := d.Readlink(context.Background(), "/link")
	if err != nil {
		t.Fatalf("Readlink: %v", err)
	}
	if target != "target.txt" {
		t.Errorf("Readlink = %q, want target.txt", target)
	}

	r, err := d.OpenFile(context.Background(), "/link")
	if err != nil {
		t.Fatalf("OpenFile through link: %v", err)
	}
	data, err := io.ReadAll(r)
	r.Close()
	if err != nil {
		t.Fatalf("read through link: %v", err)
	}
	if string(data) != "linked" {
		t.Errorf("read through link = %q, want linked", data)
	}

	if err := d.Remove(context.Background(), "/link"); err != nil {
		t.Fatalf("Remove link: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(srv.rootDir, "link")); !os.IsNotExist(err) {
		t.Errorf("symlink still exists after remove: %v", err)
	}
}

func TestIntegrationStatFS(t *testing.T) {
	srv := startSFTPServer(t)
	d := mount(t, srv)

	driver := func() (api.FSInfo, error) { return d.StatFS(context.Background(), "/") }
	// The OS reads the same filesystem independently of the driver.
	host := func() (api.FSInfo, error) {
		total, free, avail, used, err := hostStatFS(srv.rootDir)
		return api.FSInfo{Total: total, Free: free, Available: avail, Used: used}, err
	}
	pause := func() { time.Sleep(25 * time.Millisecond) }
	if err := checkStatFS(driver, host, pause); err != nil {
		t.Error(err)
	}
}

func TestIntegrationReadAt(t *testing.T) {
	srv := startSFTPServer(t)
	d := mount(t, srv)
	const body = "0123456789abcdef"
	if err := os.WriteFile(filepath.Join(srv.rootDir, "range.txt"), []byte(body), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	got, err := api.ReadAt(context.Background(), d, "/range.txt", 4, 6)
	if err != nil {
		t.Fatalf("ReadAt middle: %v", err)
	}
	if string(got) != body[4:10] {
		t.Errorf("middle range = %q, want %q", got, body[4:10])
	}
	if _, err := api.ReadAt(context.Background(), d, "/range.txt", int64(len(body)), 6); !errors.Is(err, io.EOF) {
		t.Errorf("ReadAt at end = %v, want io.EOF", err)
	}
	if _, err := api.ReadAt(context.Background(), d, "/range.txt", int64(len(body))+5, 6); !errors.Is(err, io.EOF) {
		t.Errorf("ReadAt past end = %v, want io.EOF", err)
	}
	got, err = api.ReadAt(context.Background(), d, "/range.txt", 12, 99)
	if err != nil {
		t.Fatalf("ReadAt short tail: %v", err)
	}
	if string(got) != body[12:] {
		t.Errorf("short tail = %q, want %q", got, body[12:])
	}
}

// The password arrives through a Secret and the server accepts it, which it
// does not for another value.
func TestIntegrationMountWithSecrets(t *testing.T) {
	srv := startSFTPServer(t)
	host, port, err := net.SplitHostPort(srv.addr)
	if err != nil {
		t.Fatalf("split: %v", err)
	}
	config := map[string]string{"host": host, "port": port, "user": "test", "root": srv.rootDir, "insecure_host_key": "true"}
	d := &SFTPDriver{}
	if err := api.MountWithSecrets(context.Background(), d, config, api.Secrets{"pass": api.NewMemorySecret([]byte("wrong"))}); err == nil {
		_ = d.Unmount(context.Background())
		t.Fatal("a wrong secret was accepted")
	}
	secrets := api.Secrets{"pass": api.NewMemorySecret([]byte("test"))}
	if err := api.MountWithSecrets(context.Background(), d, config, secrets); err != nil {
		t.Fatalf("MountWithSecrets: %v", err)
	}
	t.Cleanup(func() { _ = d.Unmount(context.Background()) })
	// The mount outlives the caller's secret.
	secrets.Zero()
	if _, err := d.ListDir(context.Background(), "/"); err != nil {
		t.Errorf("ListDir after the secret was wiped: %v", err)
	}
}
