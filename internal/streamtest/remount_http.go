package streamtest

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/antimatter-studios/go-networkfs/pkg/api"
)

// HTTPServer describes a fake server for one HTTP driver.
type HTTPServer struct {
	// Driver makes an unmounted driver.
	Driver func() api.Driver
	// Config mounts the server at the given base URL.
	Config func(url string) map[string]string
	// Refuse changes a config into one whose mount fails.
	Refuse func(config map[string]string)
	// Serve answers a request, or returns true for the download of
	// /file.txt, whose body it leaves to the test.
	Serve func(w http.ResponseWriter, r *http.Request) (download bool)
}

const (
	downloadStart = "start of the file, "
	downloadEnd   = "end of the file"
)

// httpBackend counts the server's open connections. A download sends the
// start of its body, and the end once finish is closed.
type httpBackend struct {
	*httptest.Server
	finish chan struct{}

	mu             sync.Mutex
	open           map[net.Conn]bool
	opened, closed int
	requests       int
}

func (b *httpBackend) counts() (open, opened, closed int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.open), b.opened, b.closed
}

func (b *httpBackend) requestCount() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.requests
}

// drained waits until every connection is closed, then checks that each was
// closed exactly once and that there was one to close.
func (b *httpBackend) drained(t *testing.T, what string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		open, opened, closed := b.counts()
		if open == 0 {
			if opened == 0 || opened != closed {
				t.Errorf("%s: %d connections opened, %d closed", what, opened, closed)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Errorf("%s: %d of %d connections stayed open", what, open, opened)
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func (s HTTPServer) start(t *testing.T) *httpBackend {
	t.Helper()
	b := &httpBackend{finish: make(chan struct{}), open: map[net.Conn]bool{}}
	b.Server = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b.mu.Lock()
		b.requests++
		b.mu.Unlock()
		_, _ = io.Copy(io.Discard, r.Body)
		if !s.Serve(w, r) {
			return
		}
		_, _ = io.WriteString(w, downloadStart)
		w.(http.Flusher).Flush()
		select {
		case <-b.finish:
		case <-r.Context().Done():
			return
		}
		_, _ = io.WriteString(w, downloadEnd)
	}))
	b.Config.ConnState = func(conn net.Conn, state http.ConnState) {
		b.mu.Lock()
		defer b.mu.Unlock()
		switch state {
		case http.StateNew:
			b.open[conn] = true
			b.opened++
		case http.StateClosed:
			delete(b.open, conn)
			b.closed++
		}
	}
	b.Start()
	t.Cleanup(b.Close)
	return b
}

// HTTPRemount checks that an HTTP driver closes a mount's connections, and
// only that mount's, when it is replaced, refused or unmounted.
func HTTPRemount(t *testing.T, s HTTPServer) {
	t.Helper()
	mount := func(t *testing.T, driver api.Driver, b *httpBackend) {
		t.Helper()
		if err := driver.Mount(context.Background(), 1, s.Config(b.URL)); err != nil {
			t.Fatal(err)
		}
		if _, err := driver.ListDir(context.Background(), 1, "/"); err != nil {
			t.Fatal(err)
		}
	}
	startDownload := func(t *testing.T, driver api.Driver) io.ReadCloser {
		t.Helper()
		reader, err := driver.OpenFile(context.Background(), 1, "/file.txt")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = reader.Close() })
		start := make([]byte, len(downloadStart))
		if _, err := io.ReadFull(reader, start); err != nil {
			t.Fatal(err)
		}
		return reader
	}
	finishDownload := func(t *testing.T, b *httpBackend, reader io.ReadCloser) {
		t.Helper()
		close(b.finish)
		if rest, err := io.ReadAll(reader); err != nil || string(rest) != downloadEnd {
			t.Errorf("rest of the download = %q, %v", rest, err)
		}
		if err := reader.Close(); err != nil {
			t.Error(err)
		}
	}

	t.Run("remount", func(t *testing.T) {
		old, replacement := s.start(t), s.start(t)
		driver := s.Driver()
		defer driver.Unmount(context.Background(), 1)
		mount(t, driver, old)
		mount(t, driver, replacement)
		old.drained(t, "the replaced mount")
		if open, _, _ := replacement.counts(); open == 0 {
			t.Error("the new mount's connection was closed")
		}
	})
	t.Run("remount during a download", func(t *testing.T) {
		old, replacement := s.start(t), s.start(t)
		driver := s.Driver()
		defer driver.Unmount(context.Background(), 1)
		mount(t, driver, old)
		reader := startDownload(t, driver)
		mount(t, driver, replacement)
		finishDownload(t, old, reader)
		old.drained(t, "the replaced mount")
	})
	t.Run("failed remount", func(t *testing.T) {
		old := s.start(t)
		refused := s
		refused.Serve = func(w http.ResponseWriter, _ *http.Request) bool {
			http.Error(w, "refused", http.StatusForbidden)
			return false
		}
		other := refused.start(t)
		driver := s.Driver()
		defer driver.Unmount(context.Background(), 1)
		mount(t, driver, old)
		stats := driver.(api.StatsProvider).Stats()
		reader := startDownload(t, driver)
		bad := s.Config(other.URL)
		if s.Refuse != nil {
			s.Refuse(bad)
		}
		if err := driver.Mount(context.Background(), 1, bad); err == nil {
			t.Fatal("the remount succeeded")
		}
		if other.requestCount() > 0 {
			other.drained(t, "the refused mount")
		}
		finishDownload(t, old, reader)
		if driver.(api.StatsProvider).Stats() != stats {
			t.Error("the failed remount replaced the counters")
		}
		before := old.requestCount()
		if _, err := driver.ListDir(context.Background(), 1, "/"); err != nil {
			t.Errorf("ListDir on the original mount: %v", err)
		}
		if old.requestCount() == before {
			t.Error("ListDir did not reach the original mount")
		}
		if err := driver.Unmount(context.Background(), 1); err != nil {
			t.Error(err)
		}
		old.drained(t, "the original mount")
	})
	t.Run("unmount", func(t *testing.T) {
		b, neighbour := s.start(t), s.start(t)
		driver, other := s.Driver(), s.Driver()
		defer other.Unmount(context.Background(), 1)
		mount(t, other, neighbour)
		mount(t, driver, b)
		reader := startDownload(t, driver)
		if err := driver.Unmount(context.Background(), 1); err != nil {
			t.Fatal(err)
		}
		if err := driver.Unmount(context.Background(), 1); err != nil {
			t.Errorf("second unmount: %v", err)
		}
		finishDownload(t, b, reader)
		b.drained(t, "the ended mount")
		if open, _, closed := neighbour.counts(); open == 0 || closed != 0 {
			t.Errorf("another mount has %d open connections, %d closed", open, closed)
		}
		if _, err := driver.ListDir(context.Background(), 1, "/"); !errors.Is(err, api.ErrNotConnected) {
			t.Errorf("ListDir after unmount: %v", err)
		}
	})
}

// HTTPUpload checks that an upload begun before a remount is sent to the
// server it was begun on. received reports whether a request carries it.
func HTTPUpload(t *testing.T, s HTTPServer, received func(*http.Request) bool) {
	t.Helper()
	serve := s.Serve
	watch := func(uploads chan<- struct{}) HTTPServer {
		watched := s
		watched.Serve = func(w http.ResponseWriter, r *http.Request) bool {
			if received(r) {
				uploads <- struct{}{}
			}
			return serve(w, r)
		}
		return watched
	}
	toOld, toNew := make(chan struct{}, 10), make(chan struct{}, 10)
	old, replacement := watch(toOld).start(t), watch(toNew).start(t)
	driver := s.Driver()
	defer driver.Unmount(context.Background(), 1)
	if err := driver.Mount(context.Background(), 1, s.Config(old.URL)); err != nil {
		t.Fatal(err)
	}
	writer, err := driver.CreateFile(context.Background(), 1, "/upload.txt")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(writer, strings.NewReader("old mount")); err != nil {
		t.Fatal(err)
	}
	if err := driver.Mount(context.Background(), 1, s.Config(replacement.URL)); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Errorf("finishing the upload: %v", err)
	}
	if len(toOld) == 0 || len(toNew) != 0 {
		t.Errorf("the upload reached the old server %d times and the new one %d times", len(toOld), len(toNew))
	}
	old.drained(t, "the replaced mount")
}

// HTTPRemountRace calls the driver while it is mounted again, for the race
// detector to see. Each call that needs a working mount must find one.
func HTTPRemountRace(t *testing.T, s HTTPServer) {
	t.Helper()
	first, second := s.start(t), s.start(t)
	close(first.finish)
	close(second.finish)
	driver := s.Driver()
	defer driver.Unmount(context.Background(), 1)
	if err := driver.Mount(context.Background(), 1, s.Config(first.URL)); err != nil {
		t.Fatal(err)
	}
	stop, done := make(chan struct{}), make(chan error, 1)
	go func() {
		for {
			if err := callEverything(driver); err != nil {
				done <- err
				return
			}
			select {
			case <-stop:
				done <- nil
				return
			default:
			}
		}
	}()
	for i := 0; i < 20; i++ {
		b := first
		if i%2 == 0 {
			b = second
		}
		if err := driver.Mount(context.Background(), 1, s.Config(b.URL)); err != nil {
			t.Errorf("remount: %v", err)
			break
		}
		time.Sleep(time.Millisecond)
	}
	close(stop)
	if err := <-done; err != nil {
		t.Errorf("a call during a remount: %v", err)
	}
}

// callEverything makes one of each call. The fake servers give no useful
// answer to some of them, so only those every server answers are checked.
func callEverything(driver api.Driver) error {
	driver.(api.StatsProvider).Stats()
	if _, err := driver.ListDir(context.Background(), 1, "/"); err != nil {
		return err
	}
	reader, err := driver.OpenFile(context.Background(), 1, "/file.txt")
	if err != nil {
		return err
	}
	if _, err := io.Copy(io.Discard, reader); err != nil {
		return err
	}
	_ = reader.Close()
	writer, err := driver.CreateFile(context.Background(), 1, "/upload.txt")
	if err != nil {
		return err
	}
	_, _ = io.WriteString(writer, "upload")
	if err := writer.Close(); err != nil {
		return err
	}
	_, _ = driver.Stat(context.Background(), 1, "/file.txt")
	_ = driver.Mkdir(context.Background(), 1, "/directory")
	_ = driver.Rename(context.Background(), 1, "/file.txt", "/directory/file.txt")
	_ = driver.Remove(context.Background(), 1, "/file.txt")
	if thumbnailer, ok := driver.(api.Thumbnailer); ok {
		_, _ = thumbnailer.GetThumbnail(context.Background(), 1, "/file.txt", 64)
	}
	if conditional, ok := driver.(api.ConditionalDriver); ok {
		if writer, err := conditional.CreateFileIfMatch(1, "/upload.txt", `"tag"`); err == nil {
			_ = writer.Close()
		}
		_ = conditional.RenameIfMatch(1, "/file.txt", "/other.txt", `"tag"`, "")
		_ = conditional.RemoveIfMatch(1, "/file.txt", `"tag"`)
	}
	return nil
}
