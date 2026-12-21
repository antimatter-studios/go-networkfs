package ftp

import (
	"bufio"
	"context"
	"fmt"
	"net"
	pathpkg "path"
	"strings"
	"testing"
	"time"
)

// fakeLenientFTP is a minimal FTP server that refuses MLST and MLSD, and
// answers LIST -d <path> with an unrelated directory listing. A lenient
// server can hand back a single directory entry whose basename happens to
// match the file asked about, which is enough for the client's LIST -d fast
// path to mistake the file for a directory.
//
// Listing a parent directory is answered correctly, which is what gives
// Stat's parent-directory fallback something true to read.
type fakeLenientFTP struct {
	addr string
	lis  net.Listener
}

const fakeLenientFileBody = "hello world"

func startLenientFTPServer(tb testing.TB) *fakeLenientFTP {
	tb.Helper()

	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		tb.Fatalf("listen: %v", err)
	}

	f := &fakeLenientFTP{addr: lis.Addr().String(), lis: lis}
	go func() {
		for {
			conn, err := lis.Accept()
			if err != nil {
				return
			}
			go f.serve(conn)
		}
	}()

	tb.Cleanup(func() { _ = lis.Close() })
	return f
}

func (f *fakeLenientFTP) serve(conn net.Conn) {
	defer conn.Close()

	reader := bufio.NewReader(conn)
	write := func(format string, args ...interface{}) {
		_, _ = fmt.Fprintf(conn, format+"\r\n", args...)
	}

	write("220 fake lenient FTP ready")

	var dataLis net.Listener
	defer func() {
		if dataLis != nil {
			_ = dataLis.Close()
		}
	}()

	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			return
		}
		line = strings.TrimRight(line, "\r\n")
		cmd, arg, _ := strings.Cut(line, " ")
		cmd = strings.ToUpper(cmd)

		switch cmd {
		case "USER":
			write("331 Password required")
		case "PASS":
			write("230 Logged in")
		case "FEAT":
			write("500 FEAT not understood")
		case "TYPE":
			write("200 Type set")
		case "EPSV":
			if dataLis != nil {
				_ = dataLis.Close()
			}
			lis, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				write("425 can't open data connection")
				continue
			}
			dataLis = lis
			port := lis.Addr().(*net.TCPAddr).Port
			write("229 Entering Extended Passive Mode (|||%d|)", port)
		case "PASV":
			write("502 PASV not implemented")
		case "MLST", "MLSD":
			write("502 %s not implemented", cmd)
		case "LIST":
			if dataLis == nil {
				write("425 use EPSV first")
				continue
			}
			write("150 Opening data connection")
			if tl, ok := dataLis.(*net.TCPListener); ok {
				_ = tl.SetDeadline(time.Now().Add(2 * time.Second))
			}
			dc, err := dataLis.Accept()
			if err != nil {
				write("425 can't accept data connection")
				continue
			}
			_, _ = dc.Write([]byte(f.listResponse(arg)))
			_ = dc.Close()
			_ = dataLis.Close()
			dataLis = nil
			write("226 Transfer complete")
		case "QUIT":
			write("221 bye")
			return
		default:
			write("502 Command not implemented")
		}
	}
}

func (f *fakeLenientFTP) listResponse(arg string) string {
	trimmed := strings.TrimSpace(arg)

	// The lenient fast path: ignore "-d" and describe the basename as a
	// directory, the way a server that does not understand the flag and
	// happens to have a matching directory entry would.
	if strings.HasPrefix(trimmed, "-d ") {
		requested := strings.TrimSpace(strings.TrimPrefix(trimmed, "-d "))
		base := pathpkg.Base(pathpkg.Clean("/" + requested))
		return fmt.Sprintf("drwxr-xr-x 2 user group 4096 Jan  1 00:00 %s\r\n", base)
	}

	clean := pathpkg.Clean("/" + trimmed)
	switch clean {
	case "/":
		return "drwxr-xr-x 2 user group 4096 Jan  1 00:00 sub\r\n"
	case "/sub":
		return fmt.Sprintf("-rw-r--r-- 1 user group %d Jan  1 00:00 a.txt\r\n", len(fakeLenientFileBody))
	default:
		return ""
	}
}

func TestStatFileOnLenientServer(t *testing.T) {
	ft := startLenientFTPServer(t)
	d := mount(t, &testFTP{addr: ft.addr})

	info, err := d.Stat(context.Background(), 7, "/sub/a.txt")
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	if info.IsDir {
		t.Error("Stat: file reported as directory")
	}
	if info.Size != int64(len(fakeLenientFileBody)) {
		t.Errorf("Stat size = %d, want %d", info.Size, len(fakeLenientFileBody))
	}
}
