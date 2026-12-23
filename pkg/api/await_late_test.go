package api

import (
	"context"
	"errors"
	"io"
	"sync/atomic"
	"testing"
	"testing/synctest"
)

// openedFile counts how the file an open returned was ended.
type openedFile struct{ closed, aborted atomic.Int32 }

func (f *openedFile) Close() error { f.closed.Add(1); return nil }

type openedReader struct{ *openedFile }

func (openedReader) Read([]byte) (int, error) { return 0, io.EOF }

type openedWriter struct{ *openedFile }

func (openedWriter) Write(p []byte) (int, error) { return len(p), nil }

// stagedWriter publishes on Close, so only Abort may end a late one.
type stagedWriter struct{ openedWriter }

func (w stagedWriter) Abort() error { w.aborted.Add(1); return nil }

func openReader(f *openedFile) (io.ReadCloser, error)   { return openedReader{f}, nil }
func openWriter(f *openedFile) (io.WriteCloser, error)  { return openedWriter{f}, nil }
func stageWriter(f *openedFile) (io.WriteCloser, error) { return stagedWriter{openedWriter{f}}, nil }

// Nobody but Await can end a file that was opened after its caller had gone.
func TestAFileOpenedAfterItsContextEndedIsClosed(t *testing.T) {
	t.Run("OpenFile", func(t *testing.T) { lateOpen(t, openReader, 1, 0) })
	t.Run("CreateFile", func(t *testing.T) { lateOpen(t, openWriter, 1, 0) })
	t.Run("CreateFile staged", func(t *testing.T) { lateOpen(t, stageWriter, 0, 1) })
}

func lateOpen[T any](t *testing.T, open func(*openedFile) (T, error), closed, aborted int32) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		file, answer := &openedFile{}, make(chan struct{})
		returned := make(chan error, 1)
		go func() {
			_, err := Await(ctx, func() (T, error) { <-answer; return open(file) })
			returned <- err
		}()
		synctest.Wait()
		cancel()
		if err := <-returned; !errors.Is(err, context.Canceled) {
			t.Fatalf("Await = %v, want context.Canceled", err)
		}
		close(answer)
		synctest.Wait()
		if c, a := file.closed.Load(), file.aborted.Load(); c != closed || a != aborted {
			t.Errorf("closed %d times and aborted %d, want %d and %d", c, a, closed, aborted)
		}
	})
}

// When the open and the end of its context arrive together, the caller either
// gets the file open or never sees it and it is closed.
func TestAFileOpenedAsItsContextEndsIsReturnedOrClosed(t *testing.T) {
	for range 2000 {
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			file, answer := &openedFile{}, make(chan struct{})
			returned := make(chan error, 1)
			go func() {
				_, err := Await(ctx, func() (io.ReadCloser, error) { <-answer; return openReader(file) })
				returned <- err
			}()
			synctest.Wait()
			go cancel()
			close(answer)
			err := <-returned
			synctest.Wait()
			want := int32(0)
			if err != nil {
				want = 1
			}
			if got := file.closed.Load(); got != want {
				t.Fatalf("Await = %v and the file was closed %d times, want %d", err, got, want)
			}
		})
		if t.Failed() {
			return
		}
	}
}
