package sftp

import (
	"bytes"
	"io"
	"net"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/antimatter-studios/go-networkfs/pkg/api"
)

// A connection whose SSH handshake fails must be closed by connect, or its
// socket is leaked until the process exits.
func TestAFailedSSHHandshakeClosesTheConnection(t *testing.T) {
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer lis.Close()

	closed := make(chan struct{})
	var once sync.Once
	go func() {
		conn, err := lis.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		// A version line over 255 bytes fails the handshake immediately
		// while the TCP connection is still open.
		if _, err := conn.Write(bytes.Repeat([]byte("A"), 300)); err != nil {
			return
		}
		_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
		if _, err := io.ReadAll(conn); err == nil {
			once.Do(func() { close(closed) })
		} else if timeout, ok := err.(net.Error); !ok || !timeout.Timeout() {
			once.Do(func() { close(closed) })
		}
	}()

	addr := lis.Addr().(*net.TCPAddr)
	m := &sftpMount{
		host: "127.0.0.1", port: addr.Port, user: "u", pass: "p",
		hostKey: ssh.InsecureIgnoreHostKey(), stats: &api.MountStats{},
	}
	if err := m.connect(); err == nil {
		t.Fatal("connect succeeded against a server that did not speak SSH")
	}
	select {
	case <-closed:
	case <-time.After(3 * time.Second):
		t.Fatal("the failed SSH connection was not closed")
	}
}
