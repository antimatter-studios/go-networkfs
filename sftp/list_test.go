package sftp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	pkgsftp "github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"

	"github.com/antimatter-studios/go-networkfs/pkg/api"
)

func streamed(t *testing.T, d *SFTPDriver, dir string) ([]api.FileInfo, error) {
	t.Helper()
	return api.CollectDir(func(yield func(api.FileInfo) error) error {
		return d.ListDirFunc(context.Background(), 1, dir, yield)
	})
}

// A streamed listing describes every entry as pkg/sftp's ReadDir does, and
// fails where it does.
func TestStreamedListingMatchesReadDir(t *testing.T) {
	srv := startSFTPServer(t)
	for _, dir := range []string{"sub dir", "sub dir/deeper", "empty"} {
		if err := os.MkdirAll(filepath.Join(srv.rootDir, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, file := range []string{"a.txt", "ü ñ.bin", "100% #1?.log", "sub dir/in.txt"} {
		if err := os.WriteFile(filepath.Join(srv.rootDir, file), []byte(file), 0o640); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("a.txt", filepath.Join(srv.rootDir, "link")); err != nil {
		t.Fatal(err)
	}
	d := mount(t, srv)
	m, release := d.mounts.Acquire()
	defer release()
	for _, dir := range []string{"/sub dir", "/sub dir/", "/empty", ""} {
		files, err := m.client.ReadDir(srv.rootDir + dir)
		if err != nil {
			t.Fatalf("ReadDir %q: %v", dir, err)
		}
		want := []api.FileInfo{}
		for _, f := range files {
			want = append(want, api.FileInfo{
				Name:    f.Name(),
				Path:    strings.TrimSuffix(dir, "/") + "/" + f.Name(),
				IsDir:   f.IsDir(),
				Size:    f.Size(),
				ModTime: f.ModTime().Unix(),
				Mode:    uint32(f.Mode()),
			})
		}
		got, err := streamed(t, d, dir)
		if err != nil || !slices.Equal(got, want) {
			t.Errorf("%q: listed %+v, %v\nReadDir %+v", dir, got, err, want)
		}
	}
	if _, err := streamed(t, d, "/missing"); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("missing: %v", err)
	}
	if err := (&SFTPDriver{}).ListDirFunc(context.Background(), 1, "/", nil); !errors.Is(err, api.ErrNotConnected) {
		t.Errorf("unconnected: %v", err)
	}
}

// The driver may be used while a listing is in progress, a nested listing of
// the same directory's children included.
func TestStreamedListingNests(t *testing.T) {
	srv := startSFTPServer(t)
	for _, dir := range []string{"a", "b"} {
		for i := range 3 {
			p := filepath.Join(srv.rootDir, dir, fmt.Sprint(i))
			if err := os.MkdirAll(p, 0o755); err != nil {
				t.Fatal(err)
			}
		}
	}
	d := mount(t, srv)
	var paths []string
	var walk func(string) error
	walk = func(dir string) error {
		return d.ListDirFunc(context.Background(), 1, dir, func(e api.FileInfo) error {
			paths = append(paths, e.Path)
			if _, err := d.Stat(context.Background(), 1, e.Path); err != nil {
				return err
			}
			return walk(e.Path)
		})
	}
	if err := walk("/"); err != nil {
		t.Fatal(err)
	}
	slices.Sort(paths)
	want := []string{"/a", "/a/0", "/a/1", "/a/2", "/b", "/b/0", "/b/1", "/b/2"}
	if !slices.Equal(paths, want) {
		t.Errorf("walked %v", paths)
	}
}

// generatedDir is a directory whose entries are made up as the server lists
// them, counting how many it has handed over.
type generatedDir struct {
	entries int64
	sent    atomic.Int64
}

func (g *generatedDir) Filelist(r *pkgsftp.Request) (pkgsftp.ListerAt, error) {
	if r.Method == "Stat" {
		return listed{generatedFile{name: "/", dir: true}}, nil
	}
	return g, nil
}

func (g *generatedDir) ListAt(page []os.FileInfo, offset int64) (int, error) {
	n := 0
	for ; n < len(page) && offset+int64(n) < g.entries; n++ {
		page[n] = generatedFile{name: fmt.Sprintf("entry-%09d", offset+int64(n))}
	}
	g.sent.Add(int64(n))
	if offset+int64(n) >= g.entries {
		return n, io.EOF
	}
	return n, nil
}

type listed []os.FileInfo

func (l listed) ListAt(page []os.FileInfo, offset int64) (int, error) {
	n := copy(page, l[offset:])
	return n, io.EOF
}

type generatedFile struct {
	name string
	dir  bool
}

func (f generatedFile) Name() string { return f.name }
func (f generatedFile) Size() int64  { return 7 }
func (f generatedFile) Mode() os.FileMode {
	if f.dir {
		return os.ModeDir | 0o755
	}
	return 0o644
}
func (f generatedFile) ModTime() time.Time { return time.Unix(1_700_000_000, 0) }
func (f generatedFile) IsDir() bool        { return f.dir }
func (f generatedFile) Sys() any           { return nil }

func serveGenerated(t *testing.T, g *generatedDir) *SFTPDriver {
	t.Helper()
	srv := startSubsystem(t, func(ch ssh.Channel) {
		handlers := pkgsftp.InMemHandler()
		handlers.FileList = g
		server := pkgsftp.NewRequestServer(ch, handlers)
		_ = server.Serve()
		_ = server.Close()
	})
	return mount(t, srv)
}

func TestStoppingAStreamedListingStopsReading(t *testing.T) {
	for name, stop := range map[string]func(context.CancelFunc) error{
		"callback": func(context.CancelFunc) error { return io.ErrClosedPipe },
		"context":  func(cancel context.CancelFunc) error { cancel(); return nil },
	} {
		g := &generatedDir{entries: 1_000_000}
		d := serveGenerated(t, g)
		ctx, cancel := context.WithCancel(context.Background())
		seen := 0
		err := d.ListDirFunc(ctx, 1, "/", func(e api.FileInfo) error {
			if e.Path != "/entry-000000000" || e.Size != 7 || e.IsDir {
				t.Errorf("%s: first entry %+v", name, e)
			}
			seen++
			return stop(cancel)
		})
		cancel()
		if !errors.Is(err, io.ErrClosedPipe) && !errors.Is(err, context.Canceled) || seen != 1 {
			t.Errorf("%s: %v after %d entries", name, err, seen)
		}
		if sent := g.sent.Load(); sent > int64(pkgsftp.MaxFilelist) {
			t.Errorf("%s: the server listed %d entries for one", name, sent)
		}
		// The listing channel is still usable after a stopped listing.
		again := 0
		err = d.ListDirFunc(context.Background(), 1, "/", func(api.FileInfo) error {
			if again++; again == 300 {
				return io.EOF
			}
			return nil
		})
		if !errors.Is(err, io.EOF) || again != 300 {
			t.Errorf("%s: then listed %d entries, %v", name, again, err)
		}
	}
}

// What a streamed listing holds does not grow with the directory.
func TestStreamedListingMemoryDoesNotGrow(t *testing.T) {
	held := func(total int64) int64 {
		d := serveGenerated(t, &generatedDir{entries: total})
		heap := func() int64 {
			runtime.GC()
			var stats runtime.MemStats
			runtime.ReadMemStats(&stats)
			return int64(stats.HeapAlloc)
		}
		before, seen, peak := heap(), int64(0), int64(0)
		if err := d.ListDirFunc(context.Background(), 1, "/", func(e api.FileInfo) error {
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
