package streamtest

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/antimatter-studios/go-networkfs/pkg/api"
)

// StallingHTTP is a WebDAV and S3 server, enough of either to mount, that
// stops answering part way: a GET sends the first bytes of a longer body and
// no more, and a PUT, DELETE or MOVE is never answered. stop ends them all,
// and is safe to call again.
func StallingHTTP(t *testing.T) (host string, stop func()) {
	t.Helper()
	release := make(chan struct{})
	var once sync.Once
	stop = func() { once.Do(func() { close(release) }) }
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Read, so that the server notices a client that has gone.
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("ETag", `"one"`)
		w.Header().Set("Last-Modified", "Tue, 01 Dec 2026 00:00:00 GMT")
		switch r.Method {
		case http.MethodOptions:
			return
		case http.MethodHead:
			w.Header().Set("Content-Length", "1000000")
			return
		case http.MethodGet:
			w.Header().Set("Content-Length", "1000000")
			_, _ = io.WriteString(w, "the first bytes")
			w.(http.Flusher).Flush()
		}
		select {
		case <-release:
		case <-r.Context().Done():
		}
		panic(http.ErrAbortHandler)
	}))
	t.Cleanup(func() { stop(); server.Close() })
	return strings.TrimPrefix(server.URL, "http://"), stop
}

// Stalled is a mounted driver whose server stops part way through a file: a
// download delivers its first bytes and no more, and the end of an upload is
// never acknowledged. Opening either succeeds at once.
type Stalled struct {
	api.Driver
	stop, closed         chan struct{}
	stopOnce, closedOnce sync.Once
}

// NewStalled returns a Stalled driver that is stopped with the test.
func NewStalled(t *testing.T) *Stalled {
	s := &Stalled{stop: make(chan struct{}), closed: make(chan struct{})}
	t.Cleanup(s.Stop)
	return s
}

// Stop fails every transfer, as a connection that is finally lost does.
func (s *Stalled) Stop() { s.stopOnce.Do(func() { close(s.stop) }) }

func (s *Stalled) Mount(context.Context, map[string]string) error { return nil }
func (s *Stalled) Unmount(context.Context) error                  { return nil }

func (s *Stalled) OpenFile(context.Context, string) (io.ReadCloser, error) {
	return &stalledReader{s: s}, nil
}

func (s *Stalled) CreateFile(context.Context, string) (io.WriteCloser, error) {
	return stalledWriter{s}, nil
}

type stalledReader struct {
	s       *Stalled
	started bool
}

func (r *stalledReader) Read(p []byte) (int, error) {
	if !r.started {
		r.started = true
		return copy(p, "the first bytes"), nil
	}
	select {
	case <-r.s.stop:
		return 0, io.ErrUnexpectedEOF
	case <-r.s.closed:
		return 0, errors.New("read of a closed download")
	}
}

func (r *stalledReader) Close() error {
	r.s.closedOnce.Do(func() { close(r.s.closed) })
	return nil
}

type stalledWriter struct{ s *Stalled }

func (w stalledWriter) Write(p []byte) (int, error) { return len(p), nil }

func (w stalledWriter) Close() error {
	<-w.s.stop
	return io.ErrUnexpectedEOF
}

// Contents checks that openfile and writefile end at their deadline when the
// server stops after the file was opened. mount mounts a driver as mount 1,
// with a deadline; each call gets a new one.
func Contents[I ~int32, E, B any, R ~int32](
	t *testing.T, mount func(*testing.T, *Stalled), path *E,
	openfile func(I, *E, *B) R, writefile func(I, *E, B) R,
) {
	t.Helper()
	var opened *Stalled
	Transfers(t, func(t *testing.T) func() {
		opened = NewStalled(t)
		mount(t, opened)
		return opened.Stop
	}, path, writefile, func(id I, path *E, out *B) R {
		got := openfile(id, path, out)
		select {
		case <-opened.closed:
		case <-time.After(patience):
			t.Error("the download was not closed after its deadline")
		}
		return got
	})
}

// Transfers is Contents for a mount of any server that stops part way. mount
// returns what stops that server.
func Transfers[I ~int32, E, B any, R ~int32](
	t *testing.T, mount func(*testing.T) func(), path *E,
	writefile func(I, *E, B) R, openfile func(I, *E, *B) R,
) {
	t.Helper()
	Each(t, mount, map[string]func(*testing.T) int{
		"openfile": func(*testing.T) int {
			var out B
			return int(openfile(1, path, &out))
		},
		"writefile": func(*testing.T) int {
			var empty B
			return int(writefile(1, path, empty))
		},
	})
}

// Each checks that every call returns 4 at its deadline, on a mount of its
// own: one that has to be stopped then says nothing about the next.
func Each(t *testing.T, mount func(*testing.T) func(), calls map[string]func(*testing.T) int) {
	t.Helper()
	for name, call := range calls {
		t.Run(name, func(t *testing.T) {
			stop := mount(t)
			Within(t, name, timedOut, stop, func() int { return call(t) })
		})
	}
}
