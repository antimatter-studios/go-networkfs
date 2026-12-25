//go:build smb_integration

package smb

import (
	"context"
	"encoding/binary"
	"net"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const encryptedShareName = "encrypted"

var smb3TransformMagic = [4]byte{0xFD, 'S', 'M', 'B'}

// frameSniffer observes one direction of the Direct TCP stream and remembers
// whether it carried an SMB3 encrypted transform header. Every Direct TCP
// message is a 4-byte big-endian length followed by that many payload bytes;
// an encrypted payload begins with the SMB3 transform protocol id.
type frameSniffer struct {
	hdr       [4]byte
	hdrLen    int
	remaining int
	prefix    [4]byte
	prefixLen int
	encrypted atomic.Bool
}

func (s *frameSniffer) feed(p []byte) {
	for len(p) > 0 {
		if s.remaining == 0 {
			n := copy(s.hdr[s.hdrLen:], p)
			s.hdrLen += n
			p = p[n:]
			if s.hdrLen < len(s.hdr) {
				continue
			}
			s.remaining = int(binary.BigEndian.Uint32(s.hdr[:]))
			s.hdrLen = 0
			s.prefixLen = 0
			continue
		}
		n := len(p)
		if n > s.remaining {
			n = s.remaining
		}
		if s.prefixLen < len(s.prefix) {
			k := len(s.prefix) - s.prefixLen
			if k > n {
				k = n
			}
			copy(s.prefix[s.prefixLen:], p[:k])
			s.prefixLen += k
			if s.prefixLen == len(s.prefix) && s.prefix == smb3TransformMagic {
				s.encrypted.Store(true)
			}
		}
		s.remaining -= n
		p = p[n:]
	}
}

type wireEncryption struct {
	clientToServer frameSniffer
	serverToClient frameSniffer
}

func (w *wireEncryption) encrypted() bool {
	return w.clientToServer.encrypted.Load() && w.serverToClient.encrypted.Load()
}

func (w *wireEncryption) seen() bool {
	return w.clientToServer.encrypted.Load() || w.serverToClient.encrypted.Load()
}

type sniffProxy struct {
	ln      net.Listener
	backend string
	stats   *wireEncryption

	mu    sync.Mutex
	conns []net.Conn
}

// startSniffProxy listens on localhost and relays to the SMB server, recording
// whether each direction carried an SMB3 encrypted frame. The driver's own
// view is not consulted: the proof is the bytes on the wire.
func startSniffProxy(t *testing.T, host, port string, stats *wireEncryption) int {
	t.Helper()
	if port == "" {
		port = "445"
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("proxy listen: %v", err)
	}
	p := &sniffProxy{ln: ln, backend: net.JoinHostPort(host, port), stats: stats}
	go p.serve()
	t.Cleanup(func() {
		_ = ln.Close()
		p.mu.Lock()
		for _, c := range p.conns {
			_ = c.Close()
		}
		p.mu.Unlock()
	})
	return ln.Addr().(*net.TCPAddr).Port
}

func (p *sniffProxy) track(c net.Conn) {
	p.mu.Lock()
	p.conns = append(p.conns, c)
	p.mu.Unlock()
}

func (p *sniffProxy) serve() {
	for {
		client, err := p.ln.Accept()
		if err != nil {
			return
		}
		p.track(client)
		go p.handle(client)
	}
}

func (p *sniffProxy) handle(client net.Conn) {
	server, err := net.DialTimeout("tcp", p.backend, 5*time.Second)
	if err != nil {
		_ = client.Close()
		return
	}
	p.track(server)
	done := make(chan struct{}, 2)
	go func() {
		p.pipe(client, server, &p.stats.clientToServer)
		done <- struct{}{}
	}()
	go func() {
		p.pipe(server, client, &p.stats.serverToClient)
		done <- struct{}{}
	}()
	<-done
	<-done
	_ = client.Close()
	_ = server.Close()
}

func (p *sniffProxy) pipe(src, dst net.Conn, sniffer *frameSniffer) {
	buf := make([]byte, 32*1024)
	for {
		n, rerr := src.Read(buf)
		if n > 0 {
			sniffer.feed(buf[:n])
			if _, werr := dst.Write(buf[:n]); werr != nil {
				return
			}
		}
		if rerr != nil {
			return
		}
	}
}

func mountConfig(t *testing.T, cfg map[string]string) *SMBDriver {
	t.Helper()
	d := &SMBDriver{}
	if err := d.Mount(context.Background(), cfg); err != nil {
		t.Fatalf("mount: %v", err)
	}
	t.Cleanup(func() { _ = d.Unmount(context.Background()) })
	return d
}

func encryptedShareConfig(t *testing.T) map[string]string {
	t.Helper()
	cfg := requireEnv(t)
	share := env("SMB_ENCRYPT_SHARE")
	if share == "" {
		share = encryptedShareName
	}
	cfg["share"] = share
	return cfg
}

// TestIntegrationEncryptionOffByDefault proves the default mount does not
// require encryption: against a plaintext share it succeeds and sends no
// encrypted frames.
func TestIntegrationEncryptionOffByDefault(t *testing.T) {
	cfg := requireEnv(t)
	stats := &wireEncryption{}
	cfg["port"] = strconv.Itoa(startSniffProxy(t, cfg["host"], cfg["port"], stats))
	d := mountConfig(t, cfg)
	if _, err := d.ListDir(context.Background(), "/"); err != nil {
		t.Fatalf("ListDir: %v", err)
	}
	if stats.seen() {
		t.Error("default mount encrypted traffic against a plaintext share; encryption is opt-in")
	}
}

// TestIntegrationEncryptionOffAllowsPlaintext checks the explicit off value
// keeps a plaintext session against a server that does not ask for encryption.
func TestIntegrationEncryptionOffAllowsPlaintext(t *testing.T) {
	cfg := requireEnv(t)
	cfg["smb_encrypt"] = "off"
	stats := &wireEncryption{}
	cfg["port"] = strconv.Itoa(startSniffProxy(t, cfg["host"], cfg["port"], stats))
	d := mountConfig(t, cfg)
	if _, err := d.ListDir(context.Background(), "/"); err != nil {
		t.Fatalf("ListDir: %v", err)
	}
	if stats.seen() {
		t.Error("smb_encrypt=off encrypted traffic against a plaintext share")
	}
}

// TestIntegrationEncryptionRequiredRefusesPlaintext proves smb_encrypt=required
// fails closed when the server does not negotiate encryption.
func TestIntegrationEncryptionRequiredRefusesPlaintext(t *testing.T) {
	cfg := requireEnv(t)
	cfg["smb_encrypt"] = "required"
	d := &SMBDriver{}
	err := d.Mount(context.Background(), cfg)
	if err == nil {
		_ = d.Unmount(context.Background())
		t.Fatal("smb_encrypt=required mounted a plaintext session")
	}
	if !strings.Contains(strings.ToLower(err.Error()), "encrypt") {
		t.Fatalf("error %q does not name encryption", err)
	}
}

// TestIntegrationEncryptionRequiredEncryptsSession proves an opt-in required
// session against a server share that requires encryption carries encrypted
// bytes in both directions and serves requests.
func TestIntegrationEncryptionRequiredEncryptsSession(t *testing.T) {
	cfg := encryptedShareConfig(t)
	cfg["smb_encrypt"] = "required"
	stats := &wireEncryption{}
	cfg["port"] = strconv.Itoa(startSniffProxy(t, cfg["host"], cfg["port"], stats))
	d := mountConfig(t, cfg)
	if _, err := d.ListDir(context.Background(), "/"); err != nil {
		t.Fatalf("ListDir: %v", err)
	}
	if !stats.encrypted() {
		t.Errorf("encrypted session not on the wire (client=%v server=%v)",
			stats.clientToServer.encrypted.Load(), stats.serverToClient.encrypted.Load())
	}
}

// TestIntegrationDefaultClientInteroperatesWithEncryptedServer proves the
// default client works with a server that requires encryption.
func TestIntegrationDefaultClientInteroperatesWithEncryptedServer(t *testing.T) {
	cfg := encryptedShareConfig(t)
	stats := &wireEncryption{}
	cfg["port"] = strconv.Itoa(startSniffProxy(t, cfg["host"], cfg["port"], stats))
	d := mountConfig(t, cfg)
	if _, err := d.ListDir(context.Background(), "/"); err != nil {
		t.Fatalf("ListDir: %v", err)
	}
	if !stats.encrypted() {
		t.Errorf("server-required encryption not on the wire (client=%v server=%v)",
			stats.clientToServer.encrypted.Load(), stats.serverToClient.encrypted.Load())
	}
}
