package sftp

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

func startKnownHostSFTPServer(t *testing.T) (*testSFTP, ssh.PublicKey) {
	t.Helper()
	dir := t.TempDir()
	hostKey := generateHostKey(t)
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
		t.Fatalf("listen: %v", err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			conn, err := lis.Accept()
			if err != nil {
				return
			}
			go serveSFTP(t, conn, cfg)
		}
	}()
	t.Cleanup(func() { _ = lis.Close(); <-done })
	return &testSFTP{addr: lis.Addr().String(), rootDir: dir}, hostKey.PublicKey()
}

func hostKeyMountConfig(srv *testSFTP, extra map[string]string) map[string]string {
	host, port, err := net.SplitHostPort(srv.addr)
	if err != nil {
		panic(err)
	}
	cfg := map[string]string{
		"host": host, "port": port, "user": "test", "pass": "test", "root": srv.rootDir,
	}
	for k, v := range extra {
		cfg[k] = v
	}
	return cfg
}

func TestSFTPHostKeyVerificationRequiredByDefault(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	other := t.TempDir()
	t.Setenv("HOME", other)
	srv, _ := startKnownHostSFTPServer(t)
	d := &SFTPDriver{}
	if err := d.Mount(context.Background(), hostKeyMountConfig(srv, nil)); err == nil {
		_ = d.Unmount(context.Background())
		t.Fatal("mount accepted an unknown host key without known_hosts or insecure_host_key=true")
	}
}

func TestSFTPHostKeyInsecureOptIn(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	srv, _ := startKnownHostSFTPServer(t)
	d := &SFTPDriver{}
	if err := d.Mount(context.Background(), hostKeyMountConfig(srv, map[string]string{"insecure_host_key": "true"})); err != nil {
		t.Fatalf("insecure_host_key=true mount: %v", err)
	}
	t.Cleanup(func() { _ = d.Unmount(context.Background()) })
	if _, err := d.ListDir(context.Background(), "/"); err != nil {
		t.Fatalf("ListDir: %v", err)
	}
}

func TestSFTPKnownHostsAcceptedAndMismatchRejected(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	srv, key := startKnownHostSFTPServer(t)
	kh := filepath.Join(t.TempDir(), "known_hosts")
	line := knownhosts.Line([]string{knownhosts.Normalize(srv.addr)}, key) + "\n"
	if err := os.WriteFile(kh, []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}

	d := &SFTPDriver{}
	if err := d.Mount(context.Background(), hostKeyMountConfig(srv, map[string]string{"known_hosts": kh})); err != nil {
		t.Fatalf("mount with matching known_hosts: %v", err)
	}
	if _, err := d.ListDir(context.Background(), "/"); err != nil {
		t.Fatalf("ListDir: %v", err)
	}
	_ = d.Unmount(context.Background())

	wrongKey := generateHostKey(t)
	wrong := filepath.Join(t.TempDir(), "known_hosts")
	line = knownhosts.Line([]string{knownhosts.Normalize(srv.addr)}, wrongKey.PublicKey()) + "\n"
	if err := os.WriteFile(wrong, []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	d2 := &SFTPDriver{}
	err := d2.Mount(context.Background(), hostKeyMountConfig(srv, map[string]string{"known_hosts": wrong}))
	if err == nil {
		_ = d2.Unmount(context.Background())
		t.Fatal("mount accepted a host key that does not match known_hosts")
	}
	if !strings.Contains(strings.ToLower(err.Error()), "key") && !strings.Contains(err.Error(), "mismatch") {
		t.Errorf("mismatch error %v does not explain the host key mismatch", err)
	}
}

func TestSFTPKnownHostsMissingFileFailsClosed(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	srv, _ := startKnownHostSFTPServer(t)
	d := &SFTPDriver{}
	cfg := hostKeyMountConfig(srv, map[string]string{"known_hosts": filepath.Join(t.TempDir(), "does-not-exist")})
	if err := d.Mount(context.Background(), cfg); err == nil {
		_ = d.Unmount(context.Background())
		t.Fatal("mount succeeded with a missing known_hosts file")
	}
}
