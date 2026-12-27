//go:build smb_integration

package smb

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"strconv"
	"sync/atomic"
	"testing"

	"github.com/antimatter-studios/go-networkfs/pkg/api"
)

func createFile(t *testing.T, d *SMBDriver, path string) {
	t.Helper()
	w, err := d.CreateFile(context.Background(), path)
	if err != nil {
		t.Fatalf("CreateFile(%q): %v", path, err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("close %q: %v", path, err)
	}
}

// Remove of a path that does not exist is api.ErrNotFound, never success
// (#265).
func TestIntegrationRemoveOfAMissingPathIsNotFound(t *testing.T) {
	d := mountIntegration(t)
	missing := uniquePath(t)
	for _, path := range []string{missing, missing + "/no/such/parent"} {
		if err := d.Remove(context.Background(), path); !errors.Is(err, api.ErrNotFound) {
			t.Errorf("Remove(%q) = %v, want api.ErrNotFound", path, err)
		}
	}
}

// Remove of a directory deletes the directory and everything below it.
func TestIntegrationRemoveDeletesADirectoryTree(t *testing.T) {
	d := mountIntegration(t)
	tree := uniquePath(t) + "-tree"
	for _, dir := range []string{tree, tree + "/sub"} {
		if err := d.Mkdir(context.Background(), dir); err != nil {
			t.Fatalf("Mkdir(%q): %v", dir, err)
		}
	}
	createFile(t, d, tree+"/a.txt")
	createFile(t, d, tree+"/sub/b.txt")

	if err := d.Remove(context.Background(), tree); err != nil {
		t.Fatalf("Remove(%q): %v", tree, err)
	}
	for _, path := range []string{tree, tree + "/a.txt", tree + "/sub/b.txt"} {
		if _, err := d.Stat(context.Background(), path); err == nil {
			t.Errorf("Stat(%q) after Remove succeeded", path)
		}
	}
}

func TestIntegrationSecondRemoveIsNotFound(t *testing.T) {
	d := mountIntegration(t)
	file, dir, full := uniquePath(t)+".txt", uniquePath(t)+"-dir", uniquePath(t)+"-full"
	createFile(t, d, file)
	for _, path := range []string{dir, full} {
		if err := d.Mkdir(context.Background(), path); err != nil {
			t.Fatalf("Mkdir(%q): %v", path, err)
		}
	}
	createFile(t, d, full+"/inside.txt")

	for _, path := range []string{file, dir, full} {
		if err := d.Remove(context.Background(), path); err != nil {
			t.Errorf("Remove(%q): %v", path, err)
		}
		if err := d.Remove(context.Background(), path); !errors.Is(err, api.ErrNotFound) {
			t.Errorf("second Remove(%q) = %v, want api.ErrNotFound", path, err)
		}
	}
}

// The server refuses to delete a file that is open without delete sharing.
func TestIntegrationRemoveReportsARefusedDelete(t *testing.T) {
	d := mountIntegration(t)
	path := uniquePath(t) + ".txt"
	createFile(t, d, path)
	t.Cleanup(func() { _ = d.Remove(context.Background(), path) })
	r, err := d.OpenFile(context.Background(), path)
	if err != nil {
		t.Fatalf("OpenFile: %v", err)
	}
	defer r.Close()

	if err := d.Remove(context.Background(), path); err == nil || errors.Is(err, api.ErrNotFound) {
		t.Errorf("Remove of an open file = %v, want the server's refusal", err)
	}
	if _, err := d.Stat(context.Background(), path); err != nil {
		t.Errorf("the refused Remove took the file away: %v", err)
	}
}

// The connection is lost after the server deleted the file and before its
// answer arrived. The driver connects again and finds nothing there, which
// does not mean there was nothing to remove.
func TestIntegrationRemoveWithALostAnswerIsNotNotFound(t *testing.T) {
	cfg := requireEnv(t)
	port, err := portFrom(cfg)
	if err != nil {
		t.Fatal(err)
	}
	proxy := &cuttingProxy{upstream: net.JoinHostPort(cfg["host"], strconv.Itoa(port))}
	cfg["host"], cfg["port"] = proxy.start(t)
	d := &SMBDriver{}
	if err := d.Mount(context.Background(), cfg); err != nil {
		t.Fatalf("mount: %v", err)
	}
	t.Cleanup(func() { _ = d.Unmount(context.Background()) })
	path := uniquePath(t) + ".txt"
	createFile(t, d, path)

	proxy.armed.Store(true)
	err = d.Remove(context.Background(), path)
	if proxy.armed.Load() {
		t.Fatal("the connection was never cut")
	}
	if errors.Is(err, api.ErrNotFound) {
		t.Errorf("Remove = %v, for a file that was there", err)
	}
	if _, err := d.Stat(context.Background(), path); err == nil {
		t.Error("the file is still there, so the answer lost was not the delete's")
	}
}

// cuttingProxy passes SMB through. Once armed, it drops the server's next
// answer to a CLOSE, the request that completes a delete, and the connection
// with it.
type cuttingProxy struct {
	upstream string
	armed    atomic.Bool
}

func (p *cuttingProxy) start(t *testing.T) (host, port string) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			go p.serve(client)
		}
	}()
	host, port, err = net.SplitHostPort(listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	return host, port
}

func (p *cuttingProxy) serve(client net.Conn) {
	defer client.Close()
	server, err := net.Dial("tcp", p.upstream)
	if err != nil {
		return
	}
	defer server.Close()
	go func() {
		_, _ = io.Copy(server, client)
		_ = server.Close()
	}()
	const command, smb2Close = 12, 6
	for {
		// A frame is a four-byte length and an SMB2 message.
		var length [4]byte
		if _, err := io.ReadFull(server, length[:]); err != nil {
			return
		}
		message := make([]byte, binary.BigEndian.Uint32(length[:]))
		if _, err := io.ReadFull(server, message); err != nil {
			return
		}
		if len(message) > command+2 && binary.LittleEndian.Uint16(message[command:]) == smb2Close &&
			p.armed.CompareAndSwap(true, false) {
			return
		}
		if _, err := client.Write(append(length[:], message...)); err != nil {
			return
		}
	}
}
