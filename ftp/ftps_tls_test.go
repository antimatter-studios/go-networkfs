package ftp

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func startImplicitFTLSServer(t *testing.T) (addr, caFile string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "127.0.0.1"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
		DNSNames:     []string{"localhost"},
	}
	certDER, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certDER})
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	tlsCert, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		t.Fatal(err)
	}
	caFile = filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(caFile, certPEM, 0o600); err != nil {
		t.Fatal(err)
	}

	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lis.Close() })
	srvCfg := &tls.Config{Certificates: []tls.Certificate{tlsCert}}
	go func() {
		for {
			conn, err := lis.Accept()
			if err != nil {
				return
			}
			go serveImplicitFTPS(conn, srvCfg)
		}
	}()
	return lis.Addr().String(), caFile
}

func serveImplicitFTPS(raw net.Conn, cfg *tls.Config) {
	defer raw.Close()
	_ = raw.SetDeadline(time.Now().Add(10 * time.Second))
	conn := tls.Server(raw, cfg)
	if err := conn.Handshake(); err != nil {
		return
	}
	r := bufio.NewReader(conn)
	say := func(line string) bool {
		_, err := conn.Write([]byte(line + "\r\n"))
		return err == nil
	}
	if !say("220 test FTPS ready") {
		return
	}
	var dataLis net.Listener
	closeData := func() {
		if dataLis != nil {
			_ = dataLis.Close()
			dataLis = nil
		}
	}
	defer closeData()
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		line = strings.TrimRight(line, "\r\n")
		cmd, _, _ := strings.Cut(line, " ")
		cmd = strings.ToUpper(cmd)
		switch cmd {
		case "USER":
			if !say("331 password required") {
				return
			}
		case "PASS":
			if !say("230 logged in") {
				return
			}
		case "SYST":
			if !say("215 UNIX Type: L8") {
				return
			}
		case "FEAT":
			if _, err := conn.Write([]byte("211-Features:\r\n UTF8\r\n EPSV\r\n PASV\r\n MLSD\r\n211 End\r\n")); err != nil {
				return
			}
		case "OPTS", "TYPE":
			if !say("200 ok") {
				return
			}
		case "PWD":
			if !say(`257 "/" is current directory`) {
				return
			}
		case "CWD":
			if !say("250 directory changed") {
				return
			}
		case "EPSV", "PASV":
			closeData()
			l, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				say("425 no data listener")
				continue
			}
			dataLis = l
			if cmd == "EPSV" {
				port := l.Addr().(*net.TCPAddr).Port
				say(fmt.Sprintf("229 Entering Extended Passive Mode (|||%d|)", port))
			} else {
				port := l.Addr().(*net.TCPAddr).Port
				say(fmt.Sprintf("227 Entering Passive Mode (127,0,0,1,%d,%d)", port/256, port%256))
			}
		case "MLSD", "LIST":
			if dataLis == nil {
				say("425 use PASV first")
				continue
			}
			if !say("150 opening data connection") {
				return
			}
			dc, err := dataLis.Accept()
			closeData()
			if err != nil {
				say("425 data connect failed")
				continue
			}
			_ = dc.SetDeadline(time.Now().Add(10 * time.Second))
			tdc := tls.Server(dc, cfg)
			if err := tdc.Handshake(); err == nil {
				if cmd == "MLSD" {
					_, _ = tdc.Write([]byte("type=dir;modify=20240101000000; /sub\r\n"))
				} else {
					_, _ = tdc.Write([]byte("drwxr-xr-x 1 owner group 0 Jan 1 00:00 sub\r\n"))
				}
			}
			_ = tdc.Close()
			if !say("226 transfer complete") {
				return
			}
		case "QUIT":
			say("221 bye")
			return
		default:
			if !say("200 ok") {
				return
			}
		}
	}
}

func ftpsConfig(t *testing.T, addr string) map[string]string {
	t.Helper()
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatal(err)
	}
	return map[string]string{
		"host": host, "port": port, "user": "admin", "pass": "admin",
		"root": "/", "ftps": "true",
	}
}

func TestFTPSVerifiesServerCertificateByDefault(t *testing.T) {
	addr, _ := startImplicitFTLSServer(t)
	d := &FTPDriver{}
	if err := d.Mount(context.Background(), ftpsConfig(t, addr)); err == nil {
		_ = d.Unmount(context.Background())
		t.Fatal("FTPS mount succeeded against an untrusted self-signed certificate with InsecureSkipVerify disabled config")
	}
}

func TestFTPSInsecureOptIn(t *testing.T) {
	addr, _ := startImplicitFTLSServer(t)
	d := &FTPDriver{}
	cfg := ftpsConfig(t, addr)
	cfg["ftps_insecure"] = "true"
	if err := d.Mount(context.Background(), cfg); err != nil {
		t.Fatalf("ftps_insecure=true mount: %v", err)
	}
	t.Cleanup(func() { _ = d.Unmount(context.Background()) })
	if _, err := d.ListDir(context.Background(), "/"); err != nil {
		t.Fatalf("ListDir: %v", err)
	}
}

func TestFTPSCAFileHonoured(t *testing.T) {
	addr, caFile := startImplicitFTLSServer(t)
	d := &FTPDriver{}
	cfg := ftpsConfig(t, addr)
	cfg["ftps_ca_file"] = caFile
	if err := d.Mount(context.Background(), cfg); err != nil {
		t.Fatalf("mount with ftps_ca_file: %v", err)
	}
	t.Cleanup(func() { _ = d.Unmount(context.Background()) })
	if _, err := d.ListDir(context.Background(), "/"); err != nil {
		t.Fatalf("ListDir: %v", err)
	}
}

func TestFTPSCAFileMissingOrInvalidRefused(t *testing.T) {
	addr, _ := startImplicitFTLSServer(t)
	for name, path := range map[string]string{
		"missing": filepath.Join(t.TempDir(), "nope.pem"),
		"garbage": func() string {
			p := filepath.Join(t.TempDir(), "bad.pem")
			if err := os.WriteFile(p, []byte("not a certificate"), 0o600); err != nil {
				t.Fatal(err)
			}
			return p
		}(),
	} {
		t.Run(name, func(t *testing.T) {
			d := &FTPDriver{}
			cfg := ftpsConfig(t, addr)
			cfg["ftps_ca_file"] = path
			if err := d.Mount(context.Background(), cfg); err == nil {
				_ = d.Unmount(context.Background())
				t.Fatalf("mount accepted invalid ftps_ca_file %q", path)
			}
		})
	}
}
