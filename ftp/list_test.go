package ftp

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/antimatter-studios/go-networkfs/pkg/api"
)

func streamed(d *FTPDriver, dir string) ([]api.FileInfo, error) {
	return api.CollectDir(func(yield func(api.FileInfo) error) error {
		return d.ListDirFunc(context.Background(), 7, dir, yield)
	})
}

// readDir is goftp's own reading of a listing, described as the driver
// describes entries: a second reader to hold the streamed one to.
func readDir(t *testing.T, d *FTPDriver, dir string) []api.FileInfo {
	t.Helper()
	client, rootPath := d.current()
	files, err := client.ReadDir(rootPath + dir)
	if err != nil {
		t.Fatalf("goftp %q: %v", dir, err)
	}
	prefix := strings.TrimSuffix(dir, "/") + "/"
	out := []api.FileInfo{}
	for _, f := range files {
		out = append(out, fileInfoFrom(f, prefix+f.Name()))
	}
	return out
}

// A streamed listing describes every entry as goftp's ReadDir does.
func TestStreamedListingMatchesReadDir(t *testing.T) {
	ft := startFTPServer(t)
	for _, dir := range []string{"sub dir", "sub dir/deeper", "empty"} {
		if err := os.MkdirAll(filepath.Join(ft.rootDir, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, file := range []string{"a.txt", "ü ñ.bin", "100% #1.log", "sub dir/in.txt"} {
		if err := os.WriteFile(filepath.Join(ft.rootDir, file), []byte(file), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	d := mount(t, ft)
	for _, dir := range []string{"/", "/sub dir", "/sub dir/", "/empty"} {
		want := readDir(t, d, dir)
		got, err := streamed(d, dir)
		if err != nil || !slices.Equal(got, want) {
			t.Errorf("%q: listed %+v, %v\ngoftp %+v", dir, got, err, want)
		}
	}
	if _, err := streamed(d, "/missing"); err == nil {
		t.Error("a missing directory was listed")
	}
	if err := (&FTPDriver{}).ListDirFunc(context.Background(), 7, "/", nil); !errors.Is(err, api.ErrNotConnected) {
		t.Errorf("unconnected: %v", err)
	}
}

// The driver may be used while a listing is in progress, nested listings
// deeper than the pool's connections included.
func TestStreamedListingNests(t *testing.T) {
	ft := startFTPServer(t)
	deep := filepath.Join(ft.rootDir, "1", "2", "3", "4", "5", "6", "7")
	if err := os.MkdirAll(deep, 0o755); err != nil {
		t.Fatal(err)
	}
	d := mount(t, ft)
	var paths []string
	var walk func(string) error
	walk = func(dir string) error {
		return d.ListDirFunc(context.Background(), 7, dir, func(e api.FileInfo) error {
			paths = append(paths, e.Path)
			if _, err := d.Stat(context.Background(), 7, e.Path); err != nil {
				return err
			}
			return walk(e.Path)
		})
	}
	if err := walk("/"); err != nil {
		t.Fatal(err)
	}
	if len(paths) != 7 || paths[6] != "/1/2/3/4/5/6/7" {
		t.Errorf("walked %v", paths)
	}
}

// scriptedFTP is an FTP server just able to log in and list. A path ending
// "big" holds entries entries, made up as they are sent; one ending in under
// holds lines, and any other is empty. With noMLSD set it refuses MLSD, and
// lists with LIST.
type scriptedFTP struct {
	entries int
	lines   []string
	under   string
	noMLSD  bool
	sent    atomic.Int64
	done    chan struct{}
}

func (s *scriptedFTP) serve(t *testing.T) string {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lis.Close() })
	s.done = make(chan struct{}, 16)
	go func() {
		for {
			conn, err := lis.Accept()
			if err != nil {
				return
			}
			go s.session(conn)
		}
	}()
	return lis.Addr().String()
}

func (s *scriptedFTP) session(conn net.Conn) {
	defer func() { _ = conn.Close() }()
	in := bufio.NewReader(conn)
	reply := func(format string, args ...any) { _, _ = fmt.Fprintf(conn, format+"\r\n", args...) }
	reply("220 ready")
	var data net.Listener
	for {
		line, err := in.ReadString('\n')
		if err != nil {
			return
		}
		cmd, arg, _ := strings.Cut(strings.TrimRight(line, "\r\n"), " ")
		switch strings.ToUpper(cmd) {
		case "USER":
			reply("331 password")
		case "PASS":
			reply("230 in")
		case "FEAT":
			reply("211 no features")
		case "EPSV":
			if data, err = net.Listen("tcp", "127.0.0.1:0"); err != nil {
				return
			}
			reply("229 Entering Extended Passive Mode (|||%d|)", data.Addr().(*net.TCPAddr).Port)
		case "MLSD", "LIST":
			if cmd == "MLSD" && s.noMLSD {
				reply("500 unknown command")
				continue
			}
			reply("150 here it comes")
			dc, err := data.Accept()
			_ = data.Close()
			if err != nil {
				return
			}
			s.send(dc, cmd, arg)
			_ = dc.Close()
			reply("226 done")
		case "QUIT":
			reply("221 bye")
			return
		default:
			reply("200 ok")
		}
	}
}

func (s *scriptedFTP) send(dc net.Conn, cmd, arg string) {
	if !strings.HasSuffix(arg, "big") {
		if !strings.HasSuffix(arg, s.under) {
			return
		}
		for _, line := range s.lines {
			_, _ = io.WriteString(dc, line+"\r\n")
		}
		return
	}
	defer func() { s.done <- struct{}{} }()
	out := bufio.NewWriter(dc)
	for i := range s.entries {
		if cmd == "MLSD" {
			fmt.Fprintf(out, "type=file;size=7;modify=20231114221320; entry-%09d\r\n", i)
		} else {
			fmt.Fprintf(out, "-rw-r--r--   1 owner    group           7 Nov 14  2023 entry-%09d\r\n", i)
		}
		if i%64 == 63 {
			if out.Flush() != nil {
				return
			}
			s.sent.Store(int64(i + 1))
		}
	}
	if out.Flush() == nil {
		s.sent.Store(int64(s.entries))
	}
}

func mountScripted(t *testing.T, s *scriptedFTP) *FTPDriver {
	t.Helper()
	host, port, _ := net.SplitHostPort(s.serve(t))
	d := &FTPDriver{}
	if err := d.Mount(context.Background(), 7, map[string]string{"host": host, "port": port, "user": "u", "pass": "p", "root": "/"}); err != nil {
		t.Fatalf("mount: %v", err)
	}
	t.Cleanup(func() { _ = d.Unmount(context.Background(), 7) })
	return d
}

// A server without MLSD is listed with LIST, ls-style and Microsoft's, as
// goftp reads it.
func TestStreamedListingWithLIST(t *testing.T) {
	d := mountScripted(t, &scriptedFTP{noMLSD: true, lines: []string{
		"total 12",
		"drwxr-xr-x   8 goftp    20            272 Jul 28 05:03 git ignored",
		"-rw-r--r--   1 goftp    20          12345 Jan  2  2020 a.txt",
		"lrwxrwxrwx   1 goftp    20              5 Jan  2  2020 link -> a.txt",
		"10-09-20  09:36PM       <DIR>          aspnet_client",
		"03-02-2023  03:15PM                 6989 Biography 2.html",
	}})
	want := readDir(t, d, "/")
	got, err := streamed(d, "/")
	if err != nil || len(got) != 5 || !slices.Equal(got, want) {
		t.Errorf("listed %+v, %v\ngoftp %+v", got, err, want)
	}
}

func TestAnUnreadableLineFailsTheListing(t *testing.T) {
	d := mountScripted(t, &scriptedFTP{under: "bad", lines: []string{"type=file;size=1;modify=20231114221320; a", "nonsense"}})
	seen := 0
	err := d.ListDirFunc(context.Background(), 7, "/bad", func(api.FileInfo) error { seen++; return nil })
	if !errors.Is(err, errListLine) || seen != 1 {
		t.Errorf("%v after %d entries", err, seen)
	}
}

func TestStoppingAStreamedListingStopsReading(t *testing.T) {
	for _, noMLSD := range []bool{false, true} {
		for name, stop := range map[string]func(context.CancelFunc) error{
			"callback": func(context.CancelFunc) error { return io.ErrClosedPipe },
			"context":  func(cancel context.CancelFunc) error { cancel(); return nil },
		} {
			s := &scriptedFTP{entries: 1_000_000, noMLSD: noMLSD}
			d := mountScripted(t, s)
			ctx, cancel := context.WithCancel(context.Background())
			seen := 0
			err := d.ListDirFunc(ctx, 7, "/big", func(e api.FileInfo) error {
				if e.Path != "/big/entry-000000000" || e.Size != 7 {
					t.Errorf("%s: first entry %+v", name, e)
				}
				seen++
				return stop(cancel)
			})
			cancel()
			if !errors.Is(err, io.ErrClosedPipe) && !errors.Is(err, context.Canceled) || seen != 1 {
				t.Errorf("%s: %v after %d entries", name, err, seen)
			}
			<-s.done
			if sent := s.sent.Load(); sent == int64(s.entries) {
				t.Errorf("%s: the server sent all %d entries", name, sent)
			}
		}
	}
}

// What a streamed listing holds does not grow with the directory.
func TestStreamedListingMemoryDoesNotGrow(t *testing.T) {
	held := func(total int) int64 {
		d := mountScripted(t, &scriptedFTP{entries: total})
		heap := func() int64 {
			runtime.GC()
			var stats runtime.MemStats
			runtime.ReadMemStats(&stats)
			return int64(stats.HeapAlloc)
		}
		before, seen, peak := heap(), 0, int64(0)
		if err := d.ListDirFunc(context.Background(), 7, "/big", func(e api.FileInfo) error {
			if !strings.HasPrefix(e.Name, "entry-") {
				return fmt.Errorf("entry %q", e.Name)
			}
			if seen++; seen == total-100 {
				peak = heap() - before
			}
			return nil
		}); err != nil || seen != total {
			t.Fatalf("%v after %d of %d", err, seen, total)
		}
		return peak
	}
	few, many := held(2000), held(200_000)
	t.Logf("held %d bytes at 2,000 entries, %d at 200,000", few, many)
	if many > few+4<<20 {
		t.Errorf("held %d bytes at 2,000 entries and %d at 200,000", few, many)
	}
}
