package ftp

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"strconv"
	"strings"
	"testing"
	"time"
)

// startPASVHostServer answers enough of the FTP protocol to mount the
// driver, and always advertises 127.0.0.2 in its PASV reply while listening
// for the data connection on 127.0.0.1. A client that dials the
// server-supplied host fails with connection refused (issue #318 L9).
func startPASVHostServer(t *testing.T) string {
	t.Helper()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go servePASVHostConn(conn)
		}
	}()

	return ln.Addr().String()
}

func servePASVHostConn(conn net.Conn) {
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	fmt.Fprint(conn, "220 ready\r\n")

	scanner := bufio.NewScanner(conn)
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) == 0 {
			continue
		}
		switch strings.ToUpper(fields[0]) {
		case "USER":
			fmt.Fprint(conn, "331 password required\r\n")
		case "PASS":
			fmt.Fprint(conn, "230 logged in\r\n")
		case "FEAT":
			fmt.Fprint(conn, "500 no features\r\n")
		case "EPSV":
			fmt.Fprint(conn, "500 EPSV not understood\r\n")
		case "PASV":
			dataLn, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				fmt.Fprint(conn, "425 cannot listen\r\n")
				continue
			}
			port := dataLn.Addr().(*net.TCPAddr).Port
			// Advertise 127.0.0.2, where nothing is listening.
			fmt.Fprintf(conn, "227 Entering Passive Mode (127,0,0,2,%d,%d)\r\n", port>>8, port&0xff)
			go func() {
				defer dataLn.Close()
				_ = dataLn.(*net.TCPListener).SetDeadline(time.Now().Add(3 * time.Second))
				if dc, err := dataLn.Accept(); err == nil {
					_ = dc.Close()
				}
			}()
		case "MLSD":
			fmt.Fprint(conn, "150 opening data connection\r\n")
			fmt.Fprint(conn, "226 transfer complete\r\n")
		case "QUIT":
			fmt.Fprint(conn, "221 goodbye\r\n")
			return
		default:
			fmt.Fprint(conn, "200 ok\r\n")
		}
	}
}

func TestPASVMountIgnoresServerSuppliedHost(t *testing.T) {
	addr := startPASVHostServer(t)
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatalf("split addr: %v", err)
	}
	if _, err := strconv.Atoi(port); err != nil {
		t.Fatalf("bad port %q", port)
	}

	d := &FTPDriver{}
	if err := d.Mount(context.Background(), map[string]string{
		"host": host,
		"port": port,
		"user": "admin",
		"pass": "admin",
	}); err != nil {
		t.Fatalf("Mount failed (PASV advertised 127.0.0.2, control host is 127.0.0.1): %v", err)
	}
	t.Cleanup(func() { _ = d.Unmount(context.Background()) })
}
