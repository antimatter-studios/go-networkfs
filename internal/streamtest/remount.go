package streamtest

import (
	"context"
	"errors"
	"io"
	"maps"
	"net"
	"testing"
	"time"

	"github.com/antimatter-studios/go-networkfs/pkg/api"
)

// RemountSession checks a single-session protocol through a TCP relay so
// the test can observe when the client actually closes its old socket. The
// old mount is replaced, or unmounted.
func RemountSession(t *testing.T, driver api.Driver, config map[string]string, active bool) {
	t.Helper()
	retireSession(t, driver, config, active, func() error { return driver.Mount(context.Background(), 1, config) })
}

// UnmountSession is RemountSession with an unmount in place of the remount.
func UnmountSession(t *testing.T, driver api.Driver, config map[string]string, active bool) {
	t.Helper()
	retireSession(t, driver, config, active, func() error {
		// The second call has no session left to close.
		return errors.Join(driver.Unmount(context.Background(), 1), driver.Unmount(context.Background(), 1))
	})
	if _, err := driver.ListDir(context.Background(), 1, "/"); !errors.Is(err, api.ErrNotConnected) {
		t.Errorf("ListDir after unmount: %v", err)
	}
}

// relay forwards one connection to backend, and closes closed once both of its
// ends are closed.
func relay(t *testing.T, backend string) (host, port string, closed <-chan struct{}) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	accepted := make(chan net.Conn, 1)
	t.Cleanup(func() {
		_ = listener.Close()
		select {
		case conn := <-accepted:
			_ = conn.Close()
		case <-done:
		}
		<-done
	})
	go func() {
		defer close(done)
		client, err := listener.Accept()
		if err != nil {
			return
		}
		defer client.Close()
		accepted <- client
		server, err := net.Dial("tcp", backend)
		if err != nil {
			return
		}
		defer server.Close()
		go func() {
			_, _ = io.Copy(client, server)
			// The client closes its own end, however the server ended.
			if tcp, ok := client.(*net.TCPConn); ok {
				_ = tcp.CloseWrite()
			}
		}()
		_, _ = io.Copy(server, client)
	}()
	host, port, err = net.SplitHostPort(listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	return host, port, done
}

func waitClosed(t *testing.T, closed <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-closed:
	case <-time.After(time.Second):
		t.Errorf("%s TCP session stayed open", what)
	}
}

func retireSession(t *testing.T, driver api.Driver, config map[string]string, active bool, retire func() error) {
	t.Helper()
	old := maps.Clone(config)
	var closed <-chan struct{}
	old["host"], old["port"], closed = relay(t, net.JoinHostPort(config["host"], config["port"]))
	var err error
	if err := driver.Mount(context.Background(), 1, old); err != nil {
		t.Fatal(err)
	}
	defer driver.Unmount(context.Background(), 1)

	var writer io.WriteCloser
	const path = "/go-networkfs-remount-upload.txt"
	if active {
		writer, err = driver.CreateFile(context.Background(), 1, path)
		if err != nil {
			t.Fatal(err)
		}
		defer writer.Close()
	}
	if err := retire(); err != nil {
		t.Fatal(err)
	}
	if active {
		defer driver.Remove(context.Background(), 1, path)
		if _, err := io.WriteString(writer, "old session"); err != nil {
			t.Fatalf("write after remount: %v", err)
		}
		if err := writer.Close(); err != nil {
			t.Fatalf("close after remount: %v", err)
		}
		// An unmounted driver is mounted again to look at the upload.
		if _, err := driver.Stat(context.Background(), 1, path); errors.Is(err, api.ErrNotConnected) {
			if err := driver.Mount(context.Background(), 1, config); err != nil {
				t.Fatal(err)
			}
		}
		if info, err := driver.Stat(context.Background(), 1, path); err != nil || info.Size != int64(len("old session")) {
			t.Errorf("stat finished upload: %+v, %v", info, err)
		}
	}
	waitClosed(t, closed, "old")
}

// FailedRemount checks that failed authentication leaves the old mount's
// path and counters intact, and no session to the server that refused it.
func FailedRemount(t *testing.T, driver api.Driver, config map[string]string) {
	t.Helper()
	if err := driver.Mount(context.Background(), 1, config); err != nil {
		t.Fatal(err)
	}
	defer driver.Unmount(context.Background(), 1)
	stats := driver.(api.StatsProvider).Stats()
	bad := maps.Clone(config)
	bad["pass"] += "-invalid"
	bad["root"] += "/nonexistent-remount-root"
	var closed <-chan struct{}
	bad["host"], bad["port"], closed = relay(t, net.JoinHostPort(config["host"], config["port"]))
	if err := driver.Mount(context.Background(), 1, bad); err == nil {
		t.Fatal("remount with wrong password succeeded")
	}
	waitClosed(t, closed, "refused")
	if driver.(api.StatsProvider).Stats() != stats {
		t.Error("failed remount replaced the counters")
	}
	if _, err := driver.ListDir(context.Background(), 1, "/"); err != nil {
		t.Errorf("list on original mount: %v", err)
	}
}
