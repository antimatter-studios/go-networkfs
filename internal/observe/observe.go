// Package observe reports the drivers' operations to the api.Observer of
// their mount.
package observe

import (
	"context"
	"io"
	"sync"
	"sync/atomic"
	"time"

	"github.com/antimatter-studios/go-networkfs/pkg/api"
)

// Slot holds the observer of a driver's current mount. The zero Slot observes
// nothing.
type Slot struct{ current atomic.Pointer[mount] }

// mount is one observed mount. A nil mount is one without an observer.
type mount struct {
	observer api.Observer

	// gate is held for reading by every callback, and for writing while the
	// mount's end makes the last ones.
	gate  sync.RWMutex
	ended bool

	mu      sync.Mutex
	running map[*operation]struct{}
}

type operation struct {
	mount    *mount
	op, path string
	start    time.Time
}

func newMount(ctx context.Context) *mount {
	observer := api.ObserverFromContext(ctx)
	if observer == (api.Observer)(api.NopObserver{}) {
		return nil
	}
	return &mount{observer: observer, running: map[*operation]struct{}{}}
}

// begin reports the start of op. It returns nil when op is not observed.
func (m *mount) begin(op, path string) *operation {
	if m == nil {
		return nil
	}
	m.gate.RLock()
	defer m.gate.RUnlock()
	if m.ended {
		return nil
	}
	o := &operation{mount: m, op: op, path: path}
	m.mu.Lock()
	m.running[o] = struct{}{}
	m.mu.Unlock()
	m.observer.OpStart(op, path)
	o.start = time.Now()
	return o
}

// end reports the end of the operation, not counting the time in excluded,
// unless the mount's end already has.
func (o *operation) end(err error, excluded time.Duration) {
	if o == nil {
		return
	}
	took := time.Since(o.start) - excluded
	o.mount.gate.RLock()
	defer o.mount.gate.RUnlock()
	if o.mount.ended {
		return
	}
	o.finish(err, took)
}

func (o *operation) finish(err error, took time.Duration) {
	o.mount.mu.Lock()
	delete(o.mount.running, o)
	o.mount.mu.Unlock()
	if err == io.EOF {
		err = nil
	}
	o.mount.observer.OpEnd(o.op, o.path, err, took)
}

// finish ends everything running on the mount, last the operation that ended
// it, if it is one of the mount's. There are no callbacks after it.
func (m *mount) finish(last *operation, err error) {
	if m == nil {
		return
	}
	m.gate.Lock()
	defer m.gate.Unlock()
	if m.ended {
		return
	}
	m.ended = true
	for o := range m.running {
		if o != last {
			o.finish(api.ErrMountEnded, time.Since(o.start))
		}
	}
	if last != nil {
		last.finish(err, time.Since(last.start))
	}
}

// Mount runs fn, which mounts the driver, observed by the observer of ctx. Once
// fn has succeeded the driver's operations are observed by it too, and the
// mount it replaced has ended.
func (s *Slot) Mount(ctx context.Context, fn func() error) error {
	next := newMount(ctx)
	o := next.begin("mount", "")
	err := api.AwaitErr(ctx, func() error {
		err := fn()
		if err == nil {
			// Also when ctx has ended and nobody waits: the mount is made.
			s.current.Swap(next).finish(nil, nil)
		}
		return err
	})
	o.end(err, 0)
	return err
}

// Unmount runs fn, which unmounts the driver, and ends the mount's
// observation. A context that has ended already leaves the driver mounted, and
// observed.
func (s *Slot) Unmount(ctx context.Context, fn func() error) error {
	m := s.current.Load()
	o := m.begin("unmount", "")
	refused := ctx.Err() != nil
	err := api.AwaitErr(ctx, fn)
	if refused {
		o.end(err, 0)
		return err
	}
	m.finish(o, err)
	s.current.CompareAndSwap(m, nil)
	return err
}

// Await is api.Await for the operation op on path.
func Await[T any](ctx context.Context, s *Slot, op, path string, fn func() (T, error)) (T, error) {
	o := s.current.Load().begin(op, path)
	value, err := api.Await(ctx, fn)
	o.end(err, 0)
	return value, err
}

// AwaitErr is api.AwaitErr for the operation op on path.
func AwaitErr(ctx context.Context, s *Slot, op, path string, fn func() error) error {
	o := s.current.Load().begin(op, path)
	err := api.AwaitErr(ctx, fn)
	o.end(err, 0)
	return err
}

// Do runs the operation op on path in the caller's goroutine.
func Do(s *Slot, op, path string, fn func() error) error {
	o := s.current.Load().begin(op, path)
	err := fn()
	o.end(err, 0)
	return err
}

// List runs a listing of path that hands its entries to yield. The time spent
// in yield is the caller's, and is not counted.
func List(s *Slot, path string, yield func(api.FileInfo) error, list func(func(api.FileInfo) error) error) error {
	o := s.current.Load().begin("list_dir", path)
	if o == nil {
		return list(yield)
	}
	var yielding time.Duration
	err := list(func(info api.FileInfo) error {
		began := time.Now()
		defer func() { yielding += time.Since(began) }()
		return yield(info)
	})
	o.end(err, yielding)
	return err
}

// Open is Await for opening path to read, and observes what the reader does.
func Open(ctx context.Context, s *Slot, path string, fn func() (io.ReadCloser, error)) (io.ReadCloser, error) {
	m := s.current.Load()
	o := m.begin("open_file", path)
	inner, err := api.Await(ctx, fn)
	o.end(err, 0)
	if m == nil || err != nil {
		return inner, err
	}
	r := &reader{inner: inner, mount: m, path: path}
	if to, ok := inner.(io.WriterTo); ok {
		return &readerTo{reader: r, to: to}, nil
	}
	return r, nil
}

// Create is Await for op, which opens path to write, and observes what the
// writer does.
func Create(ctx context.Context, s *Slot, op, path string, fn func() (io.WriteCloser, error)) (io.WriteCloser, error) {
	return DoCreate(s, op, path, func() (io.WriteCloser, error) { return api.Await(ctx, fn) })
}

// DoCreate is Create in the caller's goroutine.
func DoCreate(s *Slot, op, path string, fn func() (io.WriteCloser, error)) (io.WriteCloser, error) {
	m := s.current.Load()
	o := m.begin(op, path)
	inner, err := fn()
	o.end(err, 0)
	if m == nil || err != nil {
		return inner, err
	}
	w := &writer{inner: inner, mount: m, path: path}
	if from, ok := inner.(io.ReaderFrom); ok {
		return &writerFrom{writer: w, from: from}, nil
	}
	return w, nil
}

type reader struct {
	inner io.ReadCloser
	mount *mount
	path  string
}

func (r *reader) Read(p []byte) (int, error) {
	o := r.mount.begin("read", r.path)
	n, err := r.inner.Read(p)
	o.end(err, 0)
	return n, err
}

func (r *reader) Close() error {
	o := r.mount.begin("close", r.path)
	err := r.inner.Close()
	o.end(err, 0)
	return err
}

// readerTo keeps the driver's own way of copying a file out, which io.Copy
// prefers because it is faster. A whole copy is one read.
type readerTo struct {
	*reader
	to io.WriterTo
}

func (r *readerTo) WriteTo(w io.Writer) (int64, error) {
	o := r.mount.begin("read", r.path)
	n, err := r.to.WriteTo(w)
	o.end(err, 0)
	return n, err
}

type writer struct {
	inner io.WriteCloser
	mount *mount
	path  string
}

func (w *writer) Write(p []byte) (int, error) {
	o := w.mount.begin("write", w.path)
	n, err := w.inner.Write(p)
	o.end(err, 0)
	return n, err
}

func (w *writer) Close() error {
	o := w.mount.begin("close", w.path)
	err := w.inner.Close()
	o.end(err, 0)
	return err
}

// Abort implements api.Aborter. For a writer that is not one it does what
// api.AbortWrite does.
func (w *writer) Abort() error {
	o := w.mount.begin("abort", w.path)
	err := api.AbortWrite(w.inner)
	o.end(err, 0)
	return err
}

// Revision implements api.RevisionWriter. It is "", which stands for an unknown
// revision, for a writer that is not one.
func (w *writer) Revision() string {
	if reporter, ok := w.inner.(api.RevisionWriter); ok {
		return reporter.Revision()
	}
	return ""
}

// writerFrom is readerTo for a writer. A whole copy is one write.
type writerFrom struct {
	*writer
	from io.ReaderFrom
}

func (w *writerFrom) ReadFrom(r io.Reader) (int64, error) {
	o := w.mount.begin("write", w.path)
	n, err := w.from.ReadFrom(r)
	o.end(err, 0)
	return n, err
}
