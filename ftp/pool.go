// ftp/pool.go - One mount's FTP connections.

package ftp

import (
	"io"
	"os"
	"sync"

	"github.com/antimatter-studios/goftp"
)

// maxConnections is how many connections one mount opens at most. It is the
// client's own default, named because the pool depends on it.
const maxConnections = 5

// pool is a client whose callers wait for a connection here, not in the
// client, where a wait cannot be called off. Every operation uses one
// connection at a time, so while no more than maxConnections of them run, the
// client always has one to give. Operations therefore go through pool only.
type pool struct {
	client *goftp.Client
	slots  chan struct{}
	waits  *waits
}

func newPool(client *goftp.Client, waits *waits) *pool {
	return &pool{client: client, slots: make(chan struct{}, maxConnections), waits: waits}
}

// waits calls off every wait for a connection when a mount ends. It belongs
// to the driver, because a reconnect replaces the pool.
type waits struct {
	mu    sync.Mutex
	over  bool
	ended chan struct{}
}

// done is closed by cancel.
func (w *waits) done() <-chan struct{} {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.channel()
}

func (w *waits) channel() chan struct{} {
	if w.ended == nil {
		w.ended = make(chan struct{})
	}
	return w.ended
}

func (w *waits) cancel() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.over {
		w.over = true
		close(w.channel())
	}
}

// reset lets a new mount wait again.
func (w *waits) reset() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.over {
		w.over, w.ended = false, nil
	}
}

// do runs op with a connection to spare for it.
func (p *pool) do(op func() error) error { return p.doUnless(nil, op) }

// doUnless is do, returning errUploadAborted without running op once
// cancelled is closed, and errMountEnding once the mount is ending. An op that
// has started is not interrupted.
func (p *pool) doUnless(cancelled <-chan struct{}, op func() error) error {
	ending := p.waits.done()
	select {
	case p.slots <- struct{}{}:
		defer func() { <-p.slots }()
	case <-cancelled:
	case <-ending:
	}
	// Several may have been ready, and select picks any.
	select {
	case <-ending:
		return errMountEnding
	default:
	}
	select {
	case <-cancelled:
		return errUploadAborted
	default:
	}
	return op()
}

func (p *pool) Stat(path string) (info os.FileInfo, err error) {
	err = p.do(func() error { info, err = p.client.Stat(path); return err })
	return info, err
}

func (p *pool) ReadDir(path string) (entries []os.FileInfo, err error) {
	err = p.do(func() error { entries, err = p.client.ReadDir(path); return err })
	return entries, err
}

func (p *pool) Mkdir(path string) error {
	return p.do(func() error { _, err := p.client.Mkdir(path); return err })
}

func (p *pool) Delete(path string) error {
	return p.do(func() error { return p.client.Delete(path) })
}

func (p *pool) Rmdir(path string) error {
	return p.do(func() error { return p.client.Rmdir(path) })
}

func (p *pool) Rename(from, to string) error {
	return p.do(func() error { return p.client.Rename(from, to) })
}

func (p *pool) Retrieve(path string, dest io.Writer) error {
	return p.do(func() error { return p.client.Retrieve(path, dest) })
}

// Store uploads src, unless cancelled is closed while the upload still waits
// for a connection: the server then never hears of it.
func (p *pool) Store(path string, src io.Reader, cancelled <-chan struct{}) error {
	return p.doUnless(cancelled, func() error { return p.client.Store(path, src) })
}

func (p *pool) Close() error { return p.client.Close() }
