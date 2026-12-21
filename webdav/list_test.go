package webdav

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/antimatter-studios/go-networkfs/pkg/api"
	"github.com/antimatter-studios/go-networkfs/pkg/fsutil"
)

// revisionOf returns the entity tag gowebdav parsed from a PROPFIND, or empty
// when the server reported none.
func revisionOf(fi os.FileInfo) string {
	if tagged, ok := fi.(interface{ ETag() string }); ok {
		return strings.TrimSpace(tagged.ETag())
	}
	return ""
}

// readDir is gowebdav's own reading of a listing, described as the driver
// describes entries: a second reader to hold this one to, on whole answers.
func readDir(d *WebDAVDriver, path string) ([]api.FileInfo, error) {
	m, release := d.mounts.Acquire()
	defer release()
	files, err := m.client.ReadDir(m.fullPath(path))
	if err != nil {
		return nil, err
	}
	out := []api.FileInfo{}
	for _, f := range files {
		out = append(out, api.FileInfo{
			Name:     f.Name(),
			Path:     strings.TrimRight(path, "/") + "/" + f.Name(),
			Size:     f.Size(),
			IsDir:    f.IsDir(),
			ModTime:  f.ModTime().Unix(),
			Mode:     uint32(f.Mode()),
			Revision: revisionOf(f),
		})
	}
	return out, nil
}

// statGowebdav is gowebdav's own reading of one resource, described as the
// driver describes it.
func statGowebdav(d *WebDAVDriver, path string) (api.FileInfo, error) {
	m, release := d.mounts.Acquire()
	defer release()
	f, err := m.client.Stat(m.fullPath(path))
	if err != nil {
		return api.FileInfo{}, err
	}
	name := f.Name()
	if name == "" {
		name = fsutil.NameFromPath(path)
	}
	return api.FileInfo{
		Name:     name,
		Path:     path,
		Size:     f.Size(),
		IsDir:    f.IsDir(),
		ModTime:  f.ModTime().Unix(),
		Mode:     uint32(f.Mode()),
		Revision: revisionOf(f),
	}, nil
}

// Stat describes a resource as gowebdav reads it, and fails with the same
// error where the server refuses it.
func TestStatMatchesGowebdav(t *testing.T) {
	url, root := startWebDAVServer(t)
	if err := os.MkdirAll(filepath.Join(root, "sub dir"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{"a.txt", "ü ñ.bin", "100% #1?.log"} {
		if err := os.WriteFile(filepath.Join(root, file), []byte(file), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	d := mount(t, url)
	for _, path := range []string{"/", "/a.txt", "/ü ñ.bin", "/100% #1?.log", "/sub dir", "/sub dir/"} {
		want, err := statGowebdav(d, path)
		if err != nil {
			t.Fatalf("gowebdav %q: %v", path, err)
		}
		if got, err := d.Stat(context.Background(), 1, path); err != nil || got != want {
			t.Errorf("%q: %+v, %v\ngowebdav %+v", path, got, err, want)
		}
	}
	_, want := statGowebdav(d, "/missing")
	_, got := d.Stat(context.Background(), 1, "/missing")
	if want == nil || got == nil || got.Error() != want.Error() {
		t.Errorf("missing: %v, gowebdav %v", got, want)
	}
}

// The listing describes every entry as gowebdav reads it, and fails where
// gowebdav does.
func TestListingMatchesGowebdav(t *testing.T) {
	url, root := startWebDAVServer(t)
	for _, dir := range []string{"sub dir", "sub dir/deeper", "empty"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, file := range []string{"a.txt", "ü ñ.bin", "100% #1?.log", "sub dir/in.txt"} {
		if err := os.WriteFile(filepath.Join(root, file), []byte(file), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	d := mount(t, url)
	for _, path := range []string{"/", "/sub dir", "/sub dir/", "/empty"} {
		want, err := readDir(d, path)
		if err != nil {
			t.Fatalf("gowebdav %q: %v", path, err)
		}
		got, err := d.ListDir(context.Background(), 1, path)
		if err != nil || !slices.Equal(got, want) {
			t.Errorf("%q: listed %+v, %v\ngowebdav %+v", path, got, err, want)
		}
	}
	for _, path := range []string{"/a.txt", "/missing"} {
		_, want := readDir(d, path)
		_, got := d.ListDir(context.Background(), 1, path)
		if want == nil || got == nil || got.Error() != want.Error() {
			t.Errorf("%q: listed with %v, gowebdav %v", path, got, want)
		}
	}
	if err := (&WebDAVDriver{}).ListDirFunc(context.Background(), 1, "/", nil); !errors.Is(err, api.ErrNotConnected) {
		t.Errorf("unconnected: %v", err)
	}
}

// generatedCollection answers a listing with entries made up as they are sent,
// and records how many it managed to send. With cut set, the answer ends after
// that many.
type generatedCollection struct {
	entries, cut int
	password     string
	sent         atomic.Int64
	done         chan struct{}
}

func (g *generatedCollection) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if g.password != "" {
		if _, password, ok := r.BasicAuth(); !ok || password != g.password {
			w.Header().Set("WWW-Authenticate", `Basic realm="dav"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
	}
	if r.Method != "PROPFIND" {
		return // the mount's OPTIONS
	}
	defer close(g.done)
	w.WriteHeader(http.StatusMultiStatus)
	response := func(href, kind string) error {
		_, err := fmt.Fprintf(w, `<D:response><D:href>%s</D:href><D:propstat><D:prop><D:resourcetype>%s</D:resourcetype>`+
			`<D:getcontentlength>7</D:getcontentlength></D:prop><D:status>HTTP/1.1 200 OK</D:status></D:propstat></D:response>`, href, kind)
		return err
	}
	_, _ = io.WriteString(w, `<?xml version="1.0"?><D:multistatus xmlns:D="DAV:">`)
	if response("/", "<D:collection/>") != nil {
		return
	}
	for i := range g.entries {
		if g.cut != 0 && i == g.cut {
			return
		}
		if response(fmt.Sprintf("/entry-%09d", i), "") != nil {
			return
		}
		g.sent.Add(1)
	}
	_, _ = io.WriteString(w, `</D:multistatus>`)
}

func serveCollection(t *testing.T, g *generatedCollection) *WebDAVDriver {
	t.Helper()
	g.done = make(chan struct{})
	server := httptest.NewServer(g)
	t.Cleanup(server.Close)
	d := &WebDAVDriver{}
	if err := d.Mount(context.Background(), 1, map[string]string{"url": server.URL, "user": "u", "pass": g.password}); err != nil {
		t.Fatalf("mount: %v", err)
	}
	t.Cleanup(func() { _ = d.Unmount(context.Background(), 1) })
	return d
}

func TestStoppingAStreamedListingStopsReading(t *testing.T) {
	for name, stop := range map[string]func(context.CancelFunc) error{
		"callback": func(context.CancelFunc) error { return io.ErrClosedPipe },
		"context":  func(cancel context.CancelFunc) error { cancel(); return nil },
	} {
		g := &generatedCollection{entries: 1_000_000}
		d := serveCollection(t, g)
		ctx, cancel := context.WithCancel(context.Background())
		seen := 0
		err := d.ListDirFunc(ctx, 1, "/", func(api.FileInfo) error {
			seen++
			return stop(cancel)
		})
		cancel()
		if !errors.Is(err, io.ErrClosedPipe) && !errors.Is(err, context.Canceled) || seen != 1 {
			t.Errorf("%s: %v after %d entries", name, err, seen)
		}
		<-g.done
		if sent := g.sent.Load(); sent == int64(g.entries) {
			t.Errorf("%s: the server sent all %d entries", name, sent)
		}
	}
}

func TestStreamedListingCutShortFails(t *testing.T) {
	d := serveCollection(t, &generatedCollection{entries: 100, cut: 40})
	seen := 0
	err := d.ListDirFunc(context.Background(), 1, "/", func(api.FileInfo) error { seen++; return nil })
	if err == nil || seen != 40 {
		t.Errorf("%v after %d entries", err, seen)
	}
}

func TestStreamedListingAuthenticates(t *testing.T) {
	d := serveCollection(t, &generatedCollection{entries: 3, password: "secret"})
	entries, err := d.ListDir(context.Background(), 1, "/")
	if err != nil || len(entries) != 3 || entries[2].Path != "/entry-000000002" || entries[2].Size != 7 {
		t.Errorf("%+v, %v", entries, err)
	}
}

// What a streamed listing holds does not grow with the directory.
func TestStreamedListingMemoryDoesNotGrow(t *testing.T) {
	held := func(total int) int64 {
		d := serveCollection(t, &generatedCollection{entries: total})
		heap := func() int64 {
			runtime.GC()
			var stats runtime.MemStats
			runtime.ReadMemStats(&stats)
			return int64(stats.HeapAlloc)
		}
		before, seen, peak := heap(), 0, int64(0)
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
