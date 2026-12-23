package api

import (
	"context"
	"errors"
	"testing"
	"time"
)

// lateWriter accepts its data only once the deadline has passed.
type lateWriter struct {
	ctx               context.Context
	published, undone chan struct{}
}

func (w *lateWriter) Write(p []byte) (int, error) { <-w.ctx.Done(); return len(p), nil }
func (w *lateWriter) Close() error                { close(w.published); return nil }
func (w *lateWriter) Abort() error                { close(w.undone); return nil }

// The caller has been told that the write failed, so a file whose sending has
// not begun must not be sent afterwards.
func TestAWritePastItsDeadlineIsAbandonedNotPublished(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	w := &lateWriter{ctx: ctx, published: make(chan struct{}), undone: make(chan struct{})}
	err := WriteFileContext(ctx, uploadDriver{writer: w}, "/save", []byte("data"))
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("got %v, want %v", err, context.DeadlineExceeded)
	}
	select {
	case <-w.undone:
	case <-w.published:
		t.Error("the upload was published after its deadline")
	case <-time.After(5 * time.Second):
		t.Error("the upload was neither abandoned nor published")
	}
}
