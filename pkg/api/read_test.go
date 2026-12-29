package api

import (
	"context"
	"errors"
	"io"
	"sync"
	"testing"
	"time"
)

// blockedReader stays in Read until it is closed.
type blockedReader struct {
	started, closed chan struct{}
	startOnce       sync.Once
	closeOnce       sync.Once
}

func newBlockedReader() *blockedReader {
	return &blockedReader{started: make(chan struct{}), closed: make(chan struct{})}
}

func (r *blockedReader) Read([]byte) (int, error) {
	r.startOnce.Do(func() { close(r.started) })
	<-r.closed
	return 0, errors.New("read of a closed download")
}

func (r *blockedReader) Close() error {
	r.closeOnce.Do(func() { close(r.closed) })
	return nil
}

type blockedOpenDriver struct {
	Driver
	reader io.ReadCloser
}

func (d blockedOpenDriver) OpenFile(context.Context, string) (io.ReadCloser, error) {
	return d.reader, nil
}

// A download ended by its deadline is closed, even when the cancellation has
// many other children to visit before it reaches the callback that closes it.
func TestADownloadEndedByItsDeadlineIsClosed(t *testing.T) {
	for attempt := range 10 {
		if !downloadEndedIsClosed(t) {
			t.Fatalf("attempt %d: ReadFileContext returned without closing the download", attempt)
		}
	}
}

func downloadEndedIsClosed(t *testing.T) bool {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	children := make([]context.CancelFunc, 0, 20000)
	for range 20000 {
		_, childCancel := context.WithCancel(ctx)
		children = append(children, childCancel)
	}
	defer func() {
		cancel()
		for _, childCancel := range children {
			childCancel()
		}
	}()

	r := newBlockedReader()
	defer r.Close()
	done := make(chan error, 1)
	go func() {
		_, err := ReadFileContext(ctx, blockedOpenDriver{reader: r}, "/file")
		done <- err
	}()
	<-r.started
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("ReadFileContext = %v, want %v", err, context.Canceled)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("ReadFileContext did not return when its context ended")
	}
	select {
	case <-r.closed:
		return true
	case <-time.After(time.Second):
		return false
	}
}

// slowCloseReader's Close blocks until released; Read waits for Close to start.
type slowCloseReader struct {
	started, closing, release chan struct{}
	startOnce, closeOnce      sync.Once
	closed                    chan struct{}
}

func newSlowCloseReader() *slowCloseReader {
	return &slowCloseReader{
		started: make(chan struct{}), closing: make(chan struct{}),
		release: make(chan struct{}), closed: make(chan struct{}),
	}
}

func (r *slowCloseReader) Read([]byte) (int, error) {
	r.startOnce.Do(func() { close(r.started) })
	<-r.closing
	return 0, errors.New("read of a closed download")
}

func (r *slowCloseReader) Close() error {
	r.closeOnce.Do(func() {
		close(r.closing)
		close(r.closed)
	})
	<-r.release
	return nil
}

// ReadFileContext must not return from a context-ended call until the
// download has actually been closed, not merely asked to close.
func TestReadFileContextWaitsForTheClosingDownload(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r := newSlowCloseReader()
	done := make(chan error, 1)
	go func() {
		_, err := ReadFileContext(ctx, blockedOpenDriver{reader: r}, "/file")
		done <- err
	}()
	<-r.started
	cancel()
	<-r.closed
	select {
	case err := <-done:
		close(r.release)
		t.Fatalf("ReadFileContext returned %v while Close was still blocked", err)
	case <-time.After(100 * time.Millisecond):
	}
	close(r.release)
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("ReadFileContext = %v, want context.Canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("ReadFileContext did not return after Close finished")
	}
}
