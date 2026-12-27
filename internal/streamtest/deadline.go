package streamtest

import (
	"context"
	"io"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/antimatter-studios/go-networkfs/pkg/api"
)

// timedOut is what an export returns once its call's deadline has passed.
const timedOut = 4

// patience is how long a call given a deadline of milliseconds may take. It
// is far more than the deadline, so a slow machine is not a failure.
const patience = 5 * time.Second

// Within runs call, an export with a deadline, and fails unless it returns
// want. A call that has no deadline is ended by stop, and has failed.
func Within(t *testing.T, name string, want int, stop func(), call func() int) {
	t.Helper()
	done := make(chan int, 1)
	go func() { done <- call() }()
	select {
	case got := <-done:
		if got != want {
			t.Errorf("%s = %d at its deadline, want %d", name, got, want)
		}
	case <-time.After(patience):
		t.Errorf("%s has not returned after %v: it has no deadline", name, patience)
		stop()
		<-done
	}
}

// SilentServer accepts connections and never answers on them. stop closes
// them all, and is safe to call again.
func SilentServer(t *testing.T) (host, port string, stop func()) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var conns []net.Conn
	stopped := false
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			if stopped {
				_ = conn.Close()
			}
			conns = append(conns, conn)
			mu.Unlock()
			go func() { _, _ = io.Copy(io.Discard, conn) }()
		}
	}()
	stop = func() {
		_ = listener.Close()
		mu.Lock()
		defer mu.Unlock()
		stopped = true
		for _, conn := range conns {
			_ = conn.Close()
		}
	}
	t.Cleanup(stop)
	host, port, err = net.SplitHostPort(listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	return host, port, stop
}

// Hung is a mounted driver whose server has stopped answering: every
// operation waits for its context to end, or for Stop.
type Hung struct {
	api.Driver
	stop chan struct{}
	once sync.Once
}

// NewHung returns a Hung driver that is stopped with the test.
func NewHung(t *testing.T) *Hung {
	h := &Hung{stop: make(chan struct{})}
	t.Cleanup(h.Stop)
	return h
}

// Stop fails every operation, as a connection that is finally lost does.
func (h *Hung) Stop() { h.once.Do(func() { close(h.stop) }) }

func (h *Hung) wait(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-h.stop:
		return io.ErrUnexpectedEOF
	}
}

func (h *Hung) Mount(context.Context, map[string]string) error { return nil }
func (h *Hung) Unmount(ctx context.Context) error              { return h.wait(ctx) }
func (h *Hung) Mkdir(ctx context.Context, _ string) error      { return h.wait(ctx) }
func (h *Hung) Remove(ctx context.Context, _ string) error     { return h.wait(ctx) }
func (h *Hung) Rename(ctx context.Context, _, _ string) error  { return h.wait(ctx) }
func (h *Hung) Symlink(ctx context.Context, _, _ string) error { return h.wait(ctx) }

func (h *Hung) Stat(ctx context.Context, _ string) (api.FileInfo, error) {
	return api.FileInfo{}, h.wait(ctx)
}

func (h *Hung) ListDir(ctx context.Context, _ string) ([]api.FileInfo, error) {
	return nil, h.wait(ctx)
}

func (h *Hung) OpenFile(ctx context.Context, _ string) (io.ReadCloser, error) {
	return nil, h.wait(ctx)
}

func (h *Hung) CreateFile(ctx context.Context, _ string) (io.WriteCloser, error) {
	return nil, h.wait(ctx)
}

func (h *Hung) Readlink(ctx context.Context, _ string) (string, error) { return "", h.wait(ctx) }

func (h *Hung) StatFS(ctx context.Context, _ string) (api.FSInfo, error) {
	return api.FSInfo{}, h.wait(ctx)
}

func (h *Hung) Checksum(ctx context.Context, _, _ string) (string, error) {
	return "", h.wait(ctx)
}

// GetThumbnail makes Hung an api.Thumbnailer.
func (h *Hung) GetThumbnail(ctx context.Context, _ string, _ int) ([]byte, error) {
	return nil, h.wait(ctx)
}

// Deadlines checks the exports every archive has against h, which is mounted
// as mount 1 with a deadline. unmount comes last.
func Deadlines[I ~int32, E, B any, R ~int32](
	t *testing.T, h *Hung, path *E,
	stat, listdir func(I, *E, **E) R,
	openfile func(I, *E, *B) R, writefile func(I, *E, B) R,
	mkdir, remove func(I, *E) R, rename func(I, *E, *E) R,
	free func(*E),
) {
	t.Helper()
	Within(t, "stat", timedOut, h.Stop, func() int {
		var out *E
		defer func() { free(out) }()
		return int(stat(1, path, &out))
	})
	Within(t, "listdir", timedOut, h.Stop, func() int {
		var out *E
		defer func() { free(out) }()
		return int(listdir(1, path, &out))
	})
	Within(t, "openfile", timedOut, h.Stop, func() int {
		var out B
		return int(openfile(1, path, &out))
	})
	Within(t, "writefile", timedOut, h.Stop, func() int {
		var empty B
		return int(writefile(1, path, empty))
	})
	Within(t, "mkdir", timedOut, h.Stop, func() int { return int(mkdir(1, path)) })
	Within(t, "remove", timedOut, h.Stop, func() int { return int(remove(1, path)) })
	Within(t, "rename", timedOut, h.Stop, func() int { return int(rename(1, path, path)) })
}

// LateMount is a driver whose Mount gives up when its context ends while the
// connection it started goes on, as the drivers' mounts do.
type LateMount struct {
	api.Driver
	finish chan struct{}
	once   sync.Once
}

// NewLateMount returns a LateMount that is finished with the test.
func NewLateMount(t *testing.T) *LateMount {
	d := &LateMount{finish: make(chan struct{})}
	t.Cleanup(d.Finish)
	return d
}

// Finish lets the connection be made.
func (d *LateMount) Finish() { d.once.Do(func() { close(d.finish) }) }

func (d *LateMount) Mount(ctx context.Context, _ map[string]string) error {
	return api.AwaitErr(ctx, func() error { <-d.finish; return nil })
}

func (d *LateMount) Unmount(context.Context) error { return nil }

// SilentMount is a driver whose Mount waits until its context ends or Stop,
// for a server that accepts the connection and never answers.
type SilentMount struct {
	api.Driver
	stop chan struct{}
	once sync.Once
}

// NewSilentMount returns a SilentMount stopped with the test.
func NewSilentMount(t *testing.T) *SilentMount {
	d := &SilentMount{stop: make(chan struct{})}
	t.Cleanup(d.Stop)
	return d
}

// Stop ends a Mount that has no deadline of its own.
func (d *SilentMount) Stop() { d.once.Do(func() { close(d.stop) }) }

func (d *SilentMount) Mount(ctx context.Context, _ map[string]string) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-d.stop:
		return io.ErrUnexpectedEOF
	}
}

func (d *SilentMount) Unmount(context.Context) error { return nil }

// ThumbnailDeadline checks a get_thumbnail export ends at the call's deadline.
func ThumbnailDeadline[I ~int32, E, B any, R ~int32](
	t *testing.T, h *Hung, path *E,
	thumbnail func(I, *E, I, *B, **E) R, free func(*E),
) {
	t.Helper()
	Within(t, "get_thumbnail", timedOut, h.Stop, func() int {
		var out B
		var message *E
		rc := int(thumbnail(1, path, 64, &out, &message))
		if message != nil {
			free(message)
		}
		return rc
	})
}
