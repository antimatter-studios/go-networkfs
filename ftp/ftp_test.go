package ftp

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/antimatter-studios/go-networkfs/pkg/api"

	ftpserver "goftp.io/server/v2"
	"goftp.io/server/v2/driver/file"
)

// --- helper / pure-logic tests (no server needed) -------------------------

func TestIsConnError(t *testing.T) {
	d := &FTPDriver{}
	wantTrue := []error{
		errors.New("connection refused"),
		errors.New("use of closed network connection"),
		errors.New("something: EOF"),
		errors.New("broken pipe"),
		errors.New("connection reset by peer"),
	}
	for _, e := range wantTrue {
		if !d.isConnError(e) {
			t.Errorf("isConnError(%v) = false, want true", e)
		}
	}
	wantFalse := []error{
		nil,
		errors.New("permission denied"),
		errors.New("no such file"),
	}
	for _, e := range wantFalse {
		if d.isConnError(e) {
			t.Errorf("isConnError(%v) = true, want false", e)
		}
	}
}

func TestMountValidation(t *testing.T) {
	d := &FTPDriver{}
	// Missing host.
	if err := d.Mount(context.Background(), map[string]string{}); err == nil {
		t.Error("expected error when host is missing")
	}
	// Invalid port.
	err := d.Mount(context.Background(), map[string]string{"host": "x", "port": "notanum"})
	if err == nil {
		t.Error("expected error for invalid port")
	}
}

func TestNotConnectedOperations(t *testing.T) {
	d := &FTPDriver{}
	if _, err := d.Stat(context.Background(), "/"); err == nil {
		t.Error("Stat on unconnected driver should fail")
	}
	if _, err := d.ListDir(context.Background(), "/"); err == nil {
		t.Error("ListDir on unconnected driver should fail")
	}
	if _, err := d.OpenFile(context.Background(), "/x"); err == nil {
		t.Error("OpenFile on unconnected driver should fail")
	}
	if _, err := d.CreateFile(context.Background(), "/x"); err == nil {
		t.Error("CreateFile on unconnected driver should fail")
	}
	if err := d.Mkdir(context.Background(), "/x"); err == nil {
		t.Error("Mkdir on unconnected driver should fail")
	}
	if err := d.Remove(context.Background(), "/x"); err == nil {
		t.Error("Remove on unconnected driver should fail")
	}
	if err := d.Rename(context.Background(), "/a", "/b"); err == nil {
		t.Error("Rename on unconnected driver should fail")
	}
}

func TestName(t *testing.T) {
	if (&FTPDriver{}).Name() != "ftp" {
		t.Fatal("Name() should be ftp")
	}
}

func TestRegisteredInGlobalRegistry(t *testing.T) {
	d, ok := api.GetDriver(DriverTypeID)
	if !ok {
		t.Fatalf("driver type %d not registered", DriverTypeID)
	}
	if d.Name() != "ftp" {
		t.Fatalf("registry returned %q, want ftp", d.Name())
	}
}

// --- integration tests against an embedded FTP server --------------------

type testFTP struct {
	addr     string
	rootDir  string
	sessions *testFTPSessions
}

// testFTPSessions counts connections from Accept until the server has closed
// the session. Counting at Accept includes sessions that have yet to start.
type testFTPSessions struct {
	net.Listener
	ftpserver.DiscardLogger
	active atomic.Int64
	ended  chan struct{}

	mu       sync.Mutex
	commands map[string]int
}

func (s *testFTPSessions) PrintCommand(_ string, command string, _ string) {
	s.mu.Lock()
	if s.commands == nil {
		s.commands = make(map[string]int)
	}
	s.commands[command]++
	s.mu.Unlock()
}

func (s *testFTPSessions) commandCount(commands ...string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	total := 0
	for _, command := range commands {
		total += s.commands[command]
	}
	return total
}

func (s *testFTPSessions) Accept() (net.Conn, error) {
	conn, err := s.Listener.Accept()
	if err == nil {
		s.active.Add(1)
	}
	return conn, err
}

func (s *testFTPSessions) Print(_ string, message interface{}) {
	// goftp.io/server emits this after Session.Serve has finished running
	// commands (including uploads) and closed both sockets.
	if message == "Connection Terminated" {
		s.active.Add(-1)
		select {
		case s.ended <- struct{}{}:
		default:
		}
	}
}

func startFTPServer(tb testing.TB) *testFTP {
	tb.Helper()
	return startFTPServerWith(tb, nil)
}

func startFTPServerWith(tb testing.TB, commands map[string]ftpserver.Command) *testFTP {
	tb.Helper()
	dir := tb.TempDir()

	drv, err := file.NewDriver(dir)
	if err != nil {
		tb.Fatalf("file.NewDriver: %v", err)
	}

	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		tb.Fatalf("listen: %v", err)
	}

	sessions := &testFTPSessions{Listener: lis, ended: make(chan struct{}, 1)}
	srv, err := ftpserver.NewServer(&ftpserver.Options{
		Driver: drv,
		Perm:   ftpserver.NewSimplePerm("test", "test"),
		Auth: &ftpserver.SimpleAuth{
			Name:     "admin",
			Password: "admin",
		},
		Logger:   sessions,
		Commands: commands,
	})
	if err != nil {
		lis.Close()
		tb.Fatalf("NewServer: %v", err)
	}

	serveDone := make(chan struct{})
	go func() {
		defer close(serveDone)
		_ = srv.Serve(sessions)
	}()

	tb.Cleanup(func() {
		// Shutdown races with Serve setting server.listener. Close the
		// listener directly and join Serve before checking the session count
		// so no further Accept can increment it.
		_ = lis.Close()
		const timeout = 5 * time.Second
		timer := time.NewTimer(timeout)
		defer timer.Stop()
		select {
		case <-serveDone:
		case <-timer.C:
			tb.Errorf("FTP server at %s: accept loop did not stop within %s", lis.Addr(), timeout)
			return
		}

		// Mount cleanup runs first. Wait for the clients to disconnect and
		// for any pending uploads to finish before TempDir removes the root.
		for sessions.active.Load() > 0 {
			select {
			case <-sessions.ended:
			case <-timer.C:
				if active := sessions.active.Load(); active > 0 {
					tb.Errorf("FTP server at %s: %d session(s) still active after %s of cleanup", lis.Addr(), active, timeout)
				}
				return
			}
		}
	})

	ft := &testFTP{
		addr:     lis.Addr().String(),
		rootDir:  dir,
		sessions: sessions,
	}
	waitForFTP(tb, ft.addr)
	return ft
}

func waitForFTP(tb testing.TB, addr string) {
	tb.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		c, err := net.DialTimeout("tcp", addr, 100*time.Millisecond)
		if err == nil {
			c.Close()
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	tb.Fatalf("ftp server never became ready at %s", addr)
}

func mount(tb testing.TB, ft *testFTP) *FTPDriver {
	tb.Helper()
	return mountWith(tb, ft, nil)
}

// mountConfig is the config that mounts ft's root.
func mountConfig(tb testing.TB, ft *testFTP) map[string]string {
	tb.Helper()
	host, port, err := net.SplitHostPort(ft.addr)
	if err != nil {
		tb.Fatalf("split addr: %v", err)
	}
	if _, err := strconv.Atoi(port); err != nil {
		tb.Fatalf("bad port %q", port)
	}
	return map[string]string{
		"host": host,
		"port": port,
		"user": "admin",
		"pass": "admin",
		"root": "/",
	}
}

func mountWith(tb testing.TB, ft *testFTP, extra map[string]string) *FTPDriver {
	tb.Helper()
	config := mountConfig(tb, ft)
	for key, value := range extra {
		config[key] = value
	}
	d := &FTPDriver{}
	if err := d.Mount(context.Background(), config); err != nil {
		tb.Fatalf("mount: %v", err)
	}
	tb.Cleanup(func() { _ = d.Unmount(context.Background()) })
	return d
}

// An aborted upload never ends the transfer cleanly, and says the remote file
// may be partly written. The mount serves the next operation.
func TestIntegrationAbortedUpload(t *testing.T) {
	ft := startFTPServer(t)
	d := mount(t, ft)

	writer, err := d.CreateFile(context.Background(), "/aborted.bin")
	if err != nil {
		t.Fatalf("CreateFile: %v", err)
	}
	if _, err := writer.Write(bytes.Repeat([]byte{1}, 1<<20)); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := api.AbortWrite(writer); !errors.Is(err, api.ErrPartialWrite) {
		t.Fatalf("abort = %v, want ErrPartialWrite", err)
	}
	if err := writer.Close(); err == nil {
		t.Error("Close after an abort reported success")
	}
	if _, err := d.ListDir(context.Background(), "/"); err != nil {
		t.Errorf("the mount after an abort: %v", err)
	}
}

func TestIntegrationListDirEmpty(t *testing.T) {
	ft := startFTPServer(t)
	d := mount(t, ft)

	entries, err := d.ListDir(context.Background(), "/")
	if err != nil {
		t.Fatalf("ListDir: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("expected empty dir, got %d entries", len(entries))
	}
}

func TestIntegrationCreateListStatReadRemove(t *testing.T) {
	ft := startFTPServer(t)
	d := mount(t, ft)

	w, err := d.CreateFile(context.Background(), "/hello.txt")
	if err != nil {
		t.Fatalf("CreateFile: %v", err)
	}
	if _, err := io.WriteString(w, "hello world"); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("close writer: %v", err)
	}

	if _, err := os.Stat(filepath.Join(ft.rootDir, "hello.txt")); err != nil {
		t.Fatalf("file not written to backing dir: %v", err)
	}

	entries, err := d.ListDir(context.Background(), "/")
	if err != nil {
		t.Fatalf("ListDir: %v", err)
	}
	if len(entries) != 1 || entries[0].Name != "hello.txt" {
		t.Fatalf("unexpected entries: %+v", entries)
	}
	if entries[0].IsDir {
		t.Error("hello.txt should not be a dir")
	}
	if entries[0].Size != int64(len("hello world")) {
		t.Errorf("size = %d, want %d", entries[0].Size, len("hello world"))
	}

	// Stat must classify files correctly. The key regression my version
	// fixed was the old List-probe fallback marking every "unknown
	// entry" as a directory; upstream's MLST-with-LIST-parent fallback
	// should handle this correctly.
	info, err := d.Stat(context.Background(), "/hello.txt")
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	if info.IsDir {
		t.Error("Stat: file reported as directory")
	}
	if info.Size != int64(len("hello world")) {
		t.Errorf("Stat size = %d, want %d", info.Size, len("hello world"))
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
	if string(data) != "hello world" {
		t.Fatalf("read %q, want %q", data, "hello world")
	}

	if err := d.Remove(context.Background(), "/hello.txt"); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	if _, err := os.Stat(filepath.Join(ft.rootDir, "hello.txt")); !os.IsNotExist(err) {
		t.Fatalf("file still exists after Remove: %v", err)
	}
}

func TestIntegrationMkdirAndRename(t *testing.T) {
	ft := startFTPServer(t)
	d := mount(t, ft)

	if err := d.Mkdir(context.Background(), "/sub"); err != nil {
		t.Fatalf("Mkdir: %v", err)
	}
	info, err := os.Stat(filepath.Join(ft.rootDir, "sub"))
	if err != nil {
		t.Fatalf("backing dir missing: %v", err)
	}
	if !info.IsDir() {
		t.Fatal("backing 'sub' is not a directory")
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
	if _, err := os.Stat(filepath.Join(ft.rootDir, "sub", "b.txt")); err != nil {
		t.Fatalf("rename target missing: %v", err)
	}

	entries, err := d.ListDir(context.Background(), "/sub")
	if err != nil {
		t.Fatalf("ListDir /sub: %v", err)
	}
	names := make([]string, len(entries))
	for i, e := range entries {
		names[i] = e.Name
	}
	sort.Strings(names)
	if len(names) != 1 || names[0] != "b.txt" {
		t.Fatalf("entries=%v, want [b.txt]", names)
	}

	if err := d.Remove(context.Background(), "/sub/b.txt"); err != nil {
		t.Fatalf("remove file: %v", err)
	}
	if err := d.Remove(context.Background(), "/sub"); err != nil {
		t.Fatalf("remove dir: %v", err)
	}
}

// strictRmd is RMD/XRMD as a server that refuses a non-empty directory
// answers, unlike the embedded server's file driver which removes it whole.
type strictRmd struct{}

func (strictRmd) IsExtend() bool     { return false }
func (strictRmd) RequireParam() bool { return true }
func (strictRmd) RequireAuth() bool  { return true }

func (strictRmd) Execute(sess *ftpserver.Session, param string) {
	driver, ok := sess.Options().Driver.(*file.Driver)
	if !ok {
		sess.WriteMessage(451, "test server has no file driver")
		return
	}
	full := filepath.Join(driver.RootPath, filepath.FromSlash(sess.BuildPath(param)))
	entries, err := os.ReadDir(full)
	if err != nil {
		sess.WriteMessage(550, "Directory not found")
		return
	}
	if len(entries) > 0 {
		sess.WriteMessage(550, "Directory not empty")
		return
	}
	if err := os.Remove(full); err != nil {
		sess.WriteMessage(550, "Directory delete failed")
		return
	}
	sess.WriteMessage(250, "Directory deleted")
}

// Remove of a directory deletes the directory and everything below it.
func TestRemoveDeletesADirectoryTree(t *testing.T) {
	commands := make(map[string]ftpserver.Command)
	for name, command := range ftpserver.DefaultCommands() {
		commands[name] = command
	}
	commands["RMD"] = strictRmd{}
	commands["XRMD"] = strictRmd{}
	ft := startFTPServerWith(t, commands)
	d := mount(t, ft)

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
	if _, err := os.Stat(filepath.Join(ft.rootDir, "tree")); !os.IsNotExist(err) {
		t.Errorf("the directory tree is still there: %v", err)
	}
}

func TestIntegrationStatDirectoryVsFile(t *testing.T) {
	ft := startFTPServer(t)
	d := mount(t, ft)

	if err := d.Mkdir(context.Background(), "/mixed"); err != nil {
		t.Fatalf("Mkdir: %v", err)
	}
	w, err := d.CreateFile(context.Background(), "/mixed/a.txt")
	if err != nil {
		t.Fatalf("CreateFile: %v", err)
	}
	if _, err := io.WriteString(w, "hello"); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	fi, err := d.Stat(context.Background(), "/mixed/a.txt")
	if err != nil {
		t.Fatalf("Stat file: %v", err)
	}
	if fi.IsDir {
		t.Error("Stat: file reported as directory")
	}
	if fi.Size != 5 {
		t.Errorf("Stat: size = %d, want 5", fi.Size)
	}

	di, err := d.Stat(context.Background(), "/mixed")
	if err != nil {
		t.Fatalf("Stat dir: %v", err)
	}
	if !di.IsDir {
		t.Error("Stat: directory reported as file")
	}
}

func TestIntegrationStatRoot(t *testing.T) {
	ft := startFTPServer(t)
	d := mount(t, ft)

	info, err := d.Stat(context.Background(), "/")
	if err != nil {
		t.Fatalf("Stat /: %v", err)
	}
	if !info.IsDir {
		t.Error("Stat: root reported as file")
	}
}

func TestIntegrationStatMissing(t *testing.T) {
	ft := startFTPServer(t)
	d := mount(t, ft)

	if _, err := d.Stat(context.Background(), "/nope-not-here.txt"); err == nil {
		t.Fatal("expected error for missing path")
	}
}

// TestIntegrationStreamingWrite is specifically checking that
// CreateFile doesn't buffer the entire payload in memory before
// sending. My version used io.Pipe; a buffered-then-STOR implementation
// would still pass this test (same observable output) but exhibit the
// memory blow-up in practice. The important test is "does 256 KiB
// round-trip correctly" — memory-profile checks are out of scope here.
func TestIntegrationStreamingWrite(t *testing.T) {
	ft := startFTPServer(t)
	d := mount(t, ft)

	w, err := d.CreateFile(context.Background(), "/stream.bin")
	if err != nil {
		t.Fatalf("CreateFile: %v", err)
	}
	chunk := make([]byte, 1024)
	for i := range chunk {
		chunk[i] = byte(i % 256)
	}
	total := 256 * 1024
	for written := 0; written < total; written += len(chunk) {
		n, err := w.Write(chunk)
		if err != nil {
			t.Fatalf("Write at %d: %v", written, err)
		}
		if n != len(chunk) {
			t.Fatalf("short write %d/%d", n, len(chunk))
		}
	}
	if err := w.Close(); err != nil {
		t.Fatalf("Close: %v", err)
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
	// Spot-check the repeating pattern.
	if !bytes.Equal(got[:len(chunk)], chunk) {
		t.Error("first chunk mismatch")
	}
}

func TestIntegrationReconnectAfterDrop(t *testing.T) {
	ft := startFTPServer(t)
	d := mount(t, ft)

	// Simulate a dropped server connection by quitting the underlying
	// ServerConn. The next op should surface a connection-class error
	// that withReconnect detects, reconnect the driver, and succeed.
	if err := d.client.Close(); err != nil {
		t.Fatalf("force quit: %v", err)
	}

	if _, err := d.ListDir(context.Background(), "/"); err != nil {
		t.Fatalf("expected reconnect to succeed, got: %v", err)
	}
}

func TestIntegrationMountDefaultRootFillsSlash(t *testing.T) {
	ft := startFTPServer(t)
	host, port, _ := net.SplitHostPort(ft.addr)
	d := &FTPDriver{}
	if err := d.Mount(context.Background(), map[string]string{
		"host": host, "port": port, "user": "admin", "pass": "admin",
		// intentionally no "root"
	}); err != nil {
		t.Fatalf("mount: %v", err)
	}
	defer d.Unmount(context.Background())
	if d.rootPath != "/" {
		t.Errorf("rootPath = %q, want /", d.rootPath)
	}
}

// TestIntegrationStatsCounted runs ListDir + Stat against the embedded
// FTP server and confirms the per-mount byte counters were incremented
// in both directions. Exact byte counts are protocol-dependent (FEAT,
// PWD probes, etc.) so we only assert non-zero.
func TestIntegrationStatsCounted(t *testing.T) {
	ft := startFTPServer(t)
	d := mount(t, ft)

	if _, err := d.ListDir(context.Background(), "/"); err != nil {
		t.Fatalf("ListDir: %v", err)
	}
	if _, err := d.Stat(context.Background(), "/"); err != nil {
		t.Fatalf("Stat: %v", err)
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

func TestIntegrationMountWrongPassword(t *testing.T) {
	ft := startFTPServer(t)
	host, port, _ := net.SplitHostPort(ft.addr)
	d := &FTPDriver{}
	err := d.Mount(context.Background(), map[string]string{
		"host": host,
		"port": port,
		"user": "admin",
		"pass": "wrong",
	})
	if err == nil {
		_ = d.Unmount(context.Background())
		t.Fatal("expected mount failure with wrong password")
	}
}

// within fails the test when fn does not return in time. fn is left behind, so
// the failure is reported instead of the whole run timing out.
func within(t *testing.T, what string, fn func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { defer close(done); fn() }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatalf("%s did not return", what)
	}
}

// An upload waiting for a connection behind uploads that hold them all is
// abandoned at once, and never reaches the server afterwards.
func TestIntegrationAbandonUploadWithoutAConnection(t *testing.T) {
	ft := startFTPServer(t)
	d := mount(t, ft)
	mounts := api.NewMountManager()
	mounts.Attach(7, d)
	streams := api.NewHandles(mounts)

	var held []int64
	for i := range 5 {
		handle, err := streams.OpenWrite(7, "/held"+strconv.Itoa(i))
		if err != nil {
			t.Fatal(err)
		}
		within(t, "a write with a free connection", func() {
			if status, err := streams.Write(handle, []byte("held")); status != api.TransferOK {
				t.Errorf("write = %d, %v", status, err)
			}
		})
		held = append(held, handle)
	}
	open := func(path string) int64 {
		handle, err := streams.OpenWrite(7, path)
		if err != nil {
			t.Fatal(err)
		}
		return handle
	}

	refused := open("/refused")
	if status, _ := streams.RefuseWrite(refused, errors.New("invalid buffer")); status != api.TransferFailed {
		t.Fatalf("refused write = %d", status)
	}
	within(t, "the commit of a refused upload", func() {
		if status, _ := streams.Commit(refused); status != api.TransferFailed {
			t.Errorf("commit = %d, want %d", status, api.TransferFailed)
		}
	})

	for _, handle := range held[:4] {
		within(t, "a commit", func() {
			if status, err := streams.Commit(handle); status != api.TransferOK {
				t.Errorf("commit = %d, %v", status, err)
			}
		})
	}
	if _, err := os.Stat(filepath.Join(ft.rootDir, "refused")); !os.IsNotExist(err) {
		t.Errorf("the abandoned upload reached the server: %v", err)
	}

	// Four connections are free again: take them, and leave one waiting.
	for i := range 4 {
		handle := open("/again" + strconv.Itoa(i))
		within(t, "a write with a free connection", func() {
			if status, err := streams.Write(handle, []byte("x")); status != api.TransferOK {
				t.Errorf("write = %d, %v", status, err)
			}
		})
	}
	open("/waiting")
	within(t, "ending the mount", mounts.DetachAll)
}

// fullMount is a mount whose five connections are held by idle uploads.
func fullMount(t *testing.T) (*testFTP, *FTPDriver, *api.MountManager, *api.Handles) {
	t.Helper()
	ft := startFTPServer(t)
	d := mount(t, ft)
	mounts := api.NewMountManager()
	mounts.Attach(7, d)
	t.Cleanup(mounts.DetachAll)
	streams := api.NewHandles(mounts)
	for i := range 5 {
		handle, err := streams.OpenWrite(7, "/held"+strconv.Itoa(i))
		if err != nil {
			t.Fatal(err)
		}
		within(t, "a write with a free connection", func() {
			if status, err := streams.Write(handle, []byte("held")); status != api.TransferOK {
				t.Errorf("write = %d, %v", status, err)
			}
		})
	}
	return ft, d, mounts, streams
}

// Ending a mount frees its connections, and none of them goes to an upload
// that was waiting: the file it would have replaced is untouched.
func TestIntegrationEndingAMountStartsNoUpload(t *testing.T) {
	ft, _, mounts, streams := fullMount(t)
	for i := range 8 {
		name := "queued" + strconv.Itoa(i)
		if err := os.WriteFile(filepath.Join(ft.rootDir, name), []byte("precious"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := streams.OpenWrite(7, "/"+name); err != nil {
			t.Fatal(err)
		}
	}
	within(t, "ending the mount", mounts.DetachAll)
	for i := range 8 {
		name := "queued" + strconv.Itoa(i)
		if got, err := os.ReadFile(filepath.Join(ft.rootDir, name)); err != nil || string(got) != "precious" {
			t.Errorf("%s = %q, %v: a waiting upload was started", name, got, err)
		}
	}
}

// An operation waiting for a connection does not keep its mount from ending.
func TestIntegrationUnmountEndsWaits(t *testing.T) {
	cases := map[string]func(*testing.T, *FTPDriver, *api.MountManager, *api.Handles) func() error{
		"write": func(t *testing.T, _ *FTPDriver, _ *api.MountManager, streams *api.Handles) func() error {
			handle, err := streams.OpenWrite(7, "/sixth")
			if err != nil {
				t.Fatal(err)
			}
			return func() error { _, err := streams.Write(handle, []byte("x")); return err }
		},
		"commit": func(t *testing.T, _ *FTPDriver, _ *api.MountManager, streams *api.Handles) func() error {
			handle, err := streams.OpenWrite(7, "/sixth")
			if err != nil {
				t.Fatal(err)
			}
			return func() error { _, err := streams.Commit(handle); return err }
		},
		"open": func(_ *testing.T, _ *FTPDriver, _ *api.MountManager, streams *api.Handles) func() error {
			return func() error { _, err := streams.OpenRead(7, "/held0"); return err }
		},
		"stat": func(_ *testing.T, d *FTPDriver, mounts *api.MountManager, _ *api.Handles) func() error {
			return func() error {
				_, release, _ := mounts.Acquire(7)
				defer release()
				_, err := d.Stat(context.Background(), "/held0")
				return err
			}
		},
		"listdir": func(_ *testing.T, d *FTPDriver, mounts *api.MountManager, _ *api.Handles) func() error {
			return func() error {
				_, release, _ := mounts.Acquire(7)
				defer release()
				_, err := d.ListDir(context.Background(), "/")
				return err
			}
		},
	}
	ends := map[string]func(*api.MountManager){
		"unmount": func(m *api.MountManager) { _ = m.Unmount(context.Background(), 7) },
		"detach":  (*api.MountManager).DetachAll,
	}
	for name, prepare := range cases {
		for ending, end := range ends {
			t.Run(name+" "+ending, func(t *testing.T) {
				_, d, mounts, streams := fullMount(t)
				op := prepare(t, d, mounts, streams)
				result := make(chan error, 1)
				go func() { result <- op() }()
				select {
				case err := <-result:
					t.Fatalf("it did not wait for a connection: %v", err)
				case <-time.After(100 * time.Millisecond):
				}
				within(t, "ending the mount", func() { end(mounts) })
				within(t, "the waiting operation", func() {
					if err := <-result; !errors.Is(err, errMountEnding) {
						t.Errorf("it ended with %v, want %v", err, errMountEnding)
					}
				})
			})
		}
	}
}

// What a mount's end called off stays off: an operation that was late to ask
// the ended mount for a connection is refused, whatever was mounted since.
func TestIntegrationAnEndedMountStaysEnded(t *testing.T) {
	ft, d, mounts, _ := fullMount(t)
	if err := os.WriteFile(filepath.Join(ft.rootDir, "late"), []byte("precious"), 0o600); err != nil {
		t.Fatal(err)
	}
	ended := d.client
	within(t, "ending the mount", mounts.DetachAll)
	late := func(after string) {
		t.Helper()
		within(t, "a late upload", func() {
			if err := ended.Store("/late", strings.NewReader("x"), nil); !errors.Is(err, errMountEnding) {
				t.Errorf("after %s a late upload ended with %v, want %v", after, err, errMountEnding)
			}
		})
	}
	if err := d.Mount(context.Background(), map[string]string{}); err == nil {
		t.Fatal("a mount without a host succeeded")
	}
	late("a refused mount")

	// DetachAll abandons transfers. The fixture owns the driver lifetime.
	if err := d.Unmount(context.Background()); err != nil {
		t.Fatalf("unmounting the ended mount: %v", err)
	}

	host, port, err := net.SplitHostPort(ft.addr)
	if err != nil {
		t.Fatal(err)
	}
	if err := d.Mount(context.Background(), map[string]string{"host": host, "port": port, "user": "admin", "pass": "admin"}); err != nil {
		t.Fatalf("mounting again: %v", err)
	}
	late("a new mount")
	if got, err := os.ReadFile(filepath.Join(ft.rootDir, "late")); err != nil || string(got) != "precious" {
		t.Errorf("the file is %q, %v: a late upload reached the server", got, err)
	}
	if _, err := d.ListDir(context.Background(), "/"); err != nil {
		t.Errorf("ListDir on the new mount: %v", err)
	}
}

// A refused mount leaves a live one as it was.
func TestIntegrationRefusedMountKeepsTheOld(t *testing.T) {
	d := mount(t, startFTPServer(t))
	if err := d.Mount(context.Background(), map[string]string{}); err == nil {
		t.Fatal("a mount without a host succeeded")
	}
	if _, err := d.ListDir(context.Background(), "/"); err != nil {
		t.Errorf("ListDir after a refused mount: %v", err)
	}
}

// A successful mount ends the waits of the one it replaces, without a
// detach between them.
func TestIntegrationMountEndsTheOldWaits(t *testing.T) {
	ft, d, _, _ := fullMount(t)
	old := d.client
	result := make(chan error, 1)
	go func() { _, err := old.ReadDir("/"); result <- err }()
	host, port, err := net.SplitHostPort(ft.addr)
	if err != nil {
		t.Fatal(err)
	}
	if err := d.Mount(context.Background(), map[string]string{"host": host, "port": port, "user": "admin", "pass": "admin"}); err != nil {
		t.Fatalf("mounting again: %v", err)
	}
	within(t, "the waiting operation", func() {
		if err := <-result; !errors.Is(err, errMountEnding) {
			t.Errorf("it ended with %v, want %v", err, errMountEnding)
		}
	})
}

func TestIntegrationRemountDrainsConnections(t *testing.T) {
	old := startFTPServer(t)
	replacement := startFTPServer(t)
	d := mount(t, old)

	startUpload := func(path string) io.WriteCloser {
		t.Helper()
		w, err := d.CreateFile(context.Background(), path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = w.(api.Aborter).Abort() })
		if _, err := io.WriteString(w, "before"); err != nil {
			t.Fatal(err)
		}
		return w
	}
	idle := startUpload("/idle")
	busy := startUpload("/busy")
	if err := idle.Close(); err != nil {
		t.Fatal(err)
	}

	waitForSessions := func(want int64) {
		t.Helper()
		timer := time.NewTimer(2 * time.Second)
		defer timer.Stop()
		for old.sessions.active.Load() != want {
			select {
			case <-old.sessions.ended:
			case <-timer.C:
				t.Fatalf("old FTP server has %d sessions, want %d", old.sessions.active.Load(), want)
			}
		}
	}
	waitForSessions(2)

	host, port, err := net.SplitHostPort(replacement.addr)
	if err != nil {
		t.Fatal(err)
	}
	within(t, "remounting while an upload is in progress", func() {
		if err := d.Mount(context.Background(), map[string]string{"host": host, "port": port, "user": "admin", "pass": "admin"}); err != nil {
			t.Errorf("remount: %v", err)
		}
	})
	waitForSessions(1)

	if _, err := io.WriteString(busy, " after"); err != nil {
		t.Fatal(err)
	}
	if err := busy.Close(); err != nil {
		t.Fatal(err)
	}
	waitForSessions(0)
	if got, err := os.ReadFile(filepath.Join(old.rootDir, "busy")); err != nil || string(got) != "before after" {
		t.Errorf("upload on old mount = %q, %v", got, err)
	}
}

// A login that is refused leaves the mount, its counters and its sessions as
// they were, and no session on the server that refused it. An unmount then
// closes an idle session at once and a busy one when its upload ends.
func TestIntegrationRefusedLoginThenUnmountDrains(t *testing.T) {
	ft, refusing := startFTPServer(t), startFTPServer(t)
	d := mount(t, ft)
	stats := d.Stats()
	waitForSessions := func(ft *testFTP, want int64) {
		t.Helper()
		deadline := time.Now().Add(2 * time.Second)
		for ft.sessions.active.Load() != want {
			if time.Now().After(deadline) {
				t.Fatalf("FTP server has %d sessions, want %d", ft.sessions.active.Load(), want)
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	waitForSessions(ft, 1)
	busy, err := d.CreateFile(context.Background(), "/busy")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = busy.(api.Aborter).Abort() })
	if _, err := io.WriteString(busy, "before"); err != nil {
		t.Fatal(err)
	}
	if _, err := d.ListDir(context.Background(), "/"); err != nil {
		t.Fatal(err)
	}
	waitForSessions(ft, 2)

	host, port, err := net.SplitHostPort(refusing.addr)
	if err != nil {
		t.Fatal(err)
	}
	if err := d.Mount(context.Background(), map[string]string{"host": host, "port": port, "user": "admin", "pass": "wrong"}); err == nil {
		t.Fatal("a mount with the wrong password succeeded")
	}
	waitForSessions(refusing, 0)
	if d.Stats() != stats {
		t.Error("a refused mount replaced the counters")
	}
	if _, err := d.ListDir(context.Background(), "/"); err != nil {
		t.Errorf("ListDir after a refused mount: %v", err)
	}
	waitForSessions(ft, 2)

	for range 2 {
		if err := d.Unmount(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	waitForSessions(ft, 1)
	if _, err := io.WriteString(busy, " after"); err != nil {
		t.Fatal(err)
	}
	if err := busy.Close(); err != nil {
		t.Fatal(err)
	}
	waitForSessions(ft, 0)
	if got, err := os.ReadFile(filepath.Join(ft.rootDir, "busy")); err != nil || string(got) != "before after" {
		t.Errorf("upload = %q, %v", got, err)
	}
}

func TestIntegrationSymlinkUnsupported(t *testing.T) {
	ft := startFTPServer(t)
	d := mount(t, ft)

	if _, ok := any(d).(api.Readlinker); ok {
		t.Error("FTPDriver unexpectedly implements api.Readlinker")
	}
	if _, ok := any(d).(api.Symlinker); ok {
		t.Error("FTPDriver unexpectedly implements api.Symlinker")
	}
	if _, err := api.Readlink(context.Background(), d, "/target"); !errors.Is(err, api.ErrNotSupported) {
		t.Errorf("Readlink on FTP = %v, want ErrNotSupported", err)
	}
	if err := api.Symlink(context.Background(), d, "target.txt", "/link"); !errors.Is(err, api.ErrNotSupported) {
		t.Errorf("Symlink on FTP = %v, want ErrNotSupported", err)
	}
	if _, err := os.Lstat(filepath.Join(ft.rootDir, "link")); !os.IsNotExist(err) {
		t.Errorf("FTP created a link despite refusing: %v", err)
	}
}

func TestIntegrationStatFSUnsupported(t *testing.T) {
	ft := startFTPServer(t)
	d := mount(t, ft)

	if _, ok := any(d).(api.StatFSer); ok {
		t.Error("FTPDriver unexpectedly implements api.StatFSer")
	}
	if _, err := api.StatFS(context.Background(), d, "/"); !errors.Is(err, api.ErrNotSupported) {
		t.Errorf("StatFS on FTP = %v, want ErrNotSupported", err)
	}
}

// The in-process FTP server computes no checksums, so a checksum request is
// refused without opening or reading the file rather than downloading it.
func TestIntegrationChecksumUnsupportedByServer(t *testing.T) {
	ft := startFTPServer(t)
	d := mount(t, ft)
	if _, ok := any(d).(api.Checksumer); !ok {
		t.Error("FTPDriver does not implement api.Checksumer")
	}
	if _, err := api.Checksum(context.Background(), d, "/missing", "SHA-256"); !errors.Is(err, api.ErrNotSupported) && !errors.Is(err, api.ErrUnsupportedAlgorithm) {
		t.Errorf("Checksum = %v, want ErrNotSupported or ErrUnsupportedAlgorithm", err)
	}
}

func TestIntegrationReadAt(t *testing.T) {
	ft := startFTPServer(t)
	d := mount(t, ft)
	const body = "0123456789abcdef"
	w, err := d.CreateFile(context.Background(), "/range.txt")
	if err != nil {
		t.Fatalf("CreateFile: %v", err)
	}
	if _, err := io.WriteString(w, body); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	checkReadAt(t, context.Background(), d, "/range.txt", body)
}

func TestIntegrationReadAtClosesLargeRangesCleanly(t *testing.T) {
	ft := startFTPServer(t)
	d := mount(t, ft)
	const total = 5*64*1024 + 123
	payload := make([]byte, total)
	for i := range payload {
		payload[i] = byte(i)
	}
	w, err := d.CreateFile(context.Background(), "/large.bin")
	if err != nil {
		t.Fatalf("CreateFile: %v", err)
	}
	if _, err := w.Write(payload); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	ranges := []struct {
		name   string
		offset int64
		length int64
	}{
		{"middle", 64*1024 + 17, 64 * 1024},
		{"tail", total - 10, 10},
		{"start", 0, 1},
	}
	for _, r := range ranges {
		got, err := api.ReadAt(context.Background(), d, "/large.bin", r.offset, r.length)
		if err != nil {
			t.Fatalf("ReadAt %s: %v", r.name, err)
		}
		if !bytes.Equal(got, payload[r.offset:r.offset+r.length]) {
			t.Errorf("ReadAt %s returned the wrong bytes", r.name)
		}
	}
}

func checkReadAt(t *testing.T, ctx context.Context, d api.Driver, path, body string) {
	t.Helper()
	got, err := api.ReadAt(ctx, d, path, 4, 6)
	if err != nil {
		t.Fatalf("ReadAt middle: %v", err)
	}
	if string(got) != body[4:10] {
		t.Errorf("middle range = %q, want %q", got, body[4:10])
	}
	if _, err := api.ReadAt(ctx, d, path, int64(len(body)), 6); !errors.Is(err, io.EOF) {
		t.Errorf("ReadAt at end = %v, want io.EOF", err)
	}
	if _, err := api.ReadAt(ctx, d, path, int64(len(body))+5, 6); !errors.Is(err, io.EOF) {
		t.Errorf("ReadAt past end = %v, want io.EOF", err)
	}
	got, err = api.ReadAt(ctx, d, path, 12, 99)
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
	host, port, err := net.SplitHostPort(startFTPServer(t).addr)
	if err != nil {
		t.Fatalf("split addr: %v", err)
	}
	config := map[string]string{"host": host, "port": port, "user": "admin", "root": "/"}
	d := &FTPDriver{}
	if err := api.MountWithSecrets(context.Background(), d, config, api.Secrets{"pass": api.NewMemorySecret([]byte("wrong"))}); err == nil {
		_ = d.Unmount(context.Background())
		t.Fatal("a wrong secret was accepted")
	}
	secrets := api.Secrets{"pass": api.NewMemorySecret([]byte("admin"))}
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
