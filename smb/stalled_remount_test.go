//go:build smb_integration

package smb

import (
	"context"
	"io"
	"maps"
	"net"
	"strconv"
	"sync/atomic"
	"testing"
	"time"
)

func TestIntegrationRemountClosesStalledSession(t *testing.T) {
	cfg := requireEnv(t)
	port, err := portFrom(cfg)
	if err != nil {
		t.Fatal(err)
	}
	upstream, err := net.DialTimeout("tcp", net.JoinHostPort(cfg["host"], strconv.Itoa(port)), 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer upstream.Close()

	listener, err := net.ListenTCP("tcp", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()

	var stall atomic.Bool
	socketClosed := make(chan struct{})
	go func() {
		client, err := listener.AcceptTCP()
		if err != nil {
			return
		}
		defer client.Close()
		defer upstream.Close()
		go func() {
			_, _ = io.Copy(stallReplies{client, &stall}, upstream)
			_ = client.CloseWrite()
		}()
		_, _ = io.Copy(upstream, client)
		close(socketClosed)
	}()

	old := maps.Clone(cfg)
	old["host"], old["port"], err = net.SplitHostPort(listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	d := &SMBDriver{}
	if err := d.Mount(context.Background(), 1, old); err != nil {
		t.Fatal(err)
	}
	stall.Store(true)
	done := make(chan struct{})
	var mountErr error
	go func() {
		mountErr = d.Mount(context.Background(), 1, cfg)
		close(done)
	}()
	defer func() {
		_ = upstream.Close()
		<-done
		_ = d.Unmount(context.Background(), 1)
	}()
	select {
	case <-done:
		if mountErr != nil {
			t.Fatal(mountErr)
		}
	case <-time.After(3500 * time.Millisecond):
		t.Fatal("remount waited for a reply from the old session")
	}
	select {
	case <-socketClosed:
	case <-time.After(time.Second):
		t.Fatal("old session's socket stayed open")
	}
}

type stallReplies struct {
	io.Writer
	stall *atomic.Bool
}

func (w stallReplies) Write(p []byte) (int, error) {
	if w.stall.Load() {
		return len(p), nil
	}
	return w.Writer.Write(p)
}
