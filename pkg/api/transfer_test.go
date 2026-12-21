package api

import (
	"bytes"
	"context"
	"errors"
	"io"
	"runtime"
	"sync"
	"testing"
	"time"
)

// payloadByte is the byte a generated file holds at offset at.
func payloadByte(at int64) byte { return byte(at*7 + at>>11) }

// generated is a file of size bytes that is never held anywhere. After fail
// bytes, when fail is not zero, it returns failure.
type generated struct {
	size, at, fail    int64
	failure, closeErr error
	closed            int
}

func (g *generated) Read(p []byte) (int, error) {
	if g.fail != 0 && g.at >= g.fail {
		return 0, g.failure
	}
	left := g.size - g.at
	if left == 0 {
		return 0, io.EOF
	}
	if g.fail != 0 {
		left = min(left, g.fail-g.at)
	}
	n := int(min(int64(len(p)), left))
	for i := range p[:n] {
		p[i] = payloadByte(g.at + int64(i))
	}
	g.at += int64(n)
	return n, nil
}

func (g *generated) Close() error { g.closed++; return g.closeErr }

// sink checks an upload against the generated payload as it arrives.
type sink struct {
	at                     int64
	wrong                  bool
	longest                int
	writeErr, closeErr     error
	short                  bool
	closed, aborted        int
	block, writing         chan struct{}
	blockOnce, writingOnce sync.Once
}

func (s *sink) Write(p []byte) (int, error) {
	if s.block != nil {
		s.writingOnce.Do(func() { close(s.writing) })
		<-s.block
	}
	if s.writeErr != nil {
		return 0, s.writeErr
	}
	s.longest = max(s.longest, len(p))
	for i, b := range p {
		s.wrong = s.wrong || b != payloadByte(s.at+int64(i))
	}
	s.at += int64(len(p))
	if s.short {
		return len(p) - 1, nil
	}
	return len(p), nil
}

func (s *sink) Close() error { s.closed++; return s.closeErr }

// stagedSink is a sink that can be abandoned without a trace.
type stagedSink struct{ sink }

func (s *stagedSink) Abort() error { s.aborted++; return nil }

// transferDriver serves one reader and one writer, and records what had been
// closed or aborted when it was unmounted.
type transferDriver struct {
	statsDriver
	reader           io.ReadCloser
	writer           io.WriteCloser
	openErr          error
	closedAtUnmount  int
	unmounts         int
	observeAtUnmount func() int
}

func (d *transferDriver) OpenFile(context.Context, int, string) (io.ReadCloser, error) {
	return d.reader, d.openErr
}

func (d *transferDriver) CreateFile(context.Context, int, string) (io.WriteCloser, error) {
	return d.writer, d.openErr
}

func (d *transferDriver) Unmount(context.Context, int) error {
	d.unmounts++
	if d.observeAtUnmount != nil {
		d.closedAtUnmount = d.observeAtUnmount()
	}
	return nil
}

func mounted(d Driver) (*MountManager, *Handles) {
	m := NewMountManager()
	m.Attach(1, d)
	return m, NewHandles(m)
}

// A download and an upload of any size cost the same memory: the transfer
// allocates its chunk and nothing that grows with the file.
func TestTransferMemoryDoesNotGrowWithTheFile(t *testing.T) {
	const size = 256 << 20
	source, target := &generated{size: size}, &sink{}
	_, handles := mounted(&transferDriver{reader: source, writer: target})
	// The caller's buffer is larger than a chunk, and is not the transfer's.
	buf := make([]byte, 3*TransferChunk)

	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)

	down, err := handles.OpenRead(1, "/big")
	if err != nil {
		t.Fatal(err)
	}
	up, err := handles.OpenWrite(1, "/copy")
	if err != nil {
		t.Fatal(err)
	}
	var total int64
	for {
		n, status, err := handles.Read(down, buf)
		if status == TransferEnd {
			break
		}
		if status != TransferOK || err != nil || n == 0 || n > TransferChunk {
			t.Fatalf("read = %d, status %d, %v", n, status, err)
		}
		total += int64(n)
		if status, err := handles.Write(up, buf[:n]); status != TransferOK {
			t.Fatalf("write: status %d, %v", status, err)
		}
	}
	// A longer write goes to the driver in chunks.
	for i := range buf {
		buf[i] = payloadByte(size + int64(i))
	}
	if status, err := handles.Write(up, buf); status != TransferOK {
		t.Fatalf("long write: status %d, %v", status, err)
	}
	if status, err := handles.Commit(up); status != TransferOK {
		t.Fatalf("commit: status %d, %v", status, err)
	}
	if status, err := handles.Close(down); status != TransferOK {
		t.Fatalf("close: status %d, %v", status, err)
	}

	runtime.ReadMemStats(&after)
	if grew := after.TotalAlloc - before.TotalAlloc; grew > 4*TransferChunk {
		t.Errorf("streaming %d bytes allocated %d", size, grew)
	}
	if total != size || target.at != size+int64(len(buf)) || target.wrong || target.longest > TransferChunk {
		t.Errorf("read %d, wrote %d, wrong %v, longest write %d", total, target.at, target.wrong, target.longest)
	}
	if source.closed != 1 || target.closed != 1 {
		t.Errorf("reader closed %d times, writer %d", source.closed, target.closed)
	}
}

// A download that fails part-way delivers its prefix and then the failure,
// on that read and every later one, and never reports the end.
func TestPartialDownloadNeverEndsCleanly(t *testing.T) {
	boom := errors.New("connection lost")
	for name, source := range map[string]*generated{
		"read error":  {size: 1000, fail: 600, failure: boom},
		"cut short":   {size: 1000, fail: 600, failure: io.ErrUnexpectedEOF},
		"close error": {size: 600, closeErr: boom},
	} {
		t.Run(name, func(t *testing.T) {
			_, handles := mounted(&transferDriver{reader: source})
			h, err := handles.OpenRead(1, "/f")
			if err != nil {
				t.Fatal(err)
			}
			var got []byte
			buf := make([]byte, 250)
			var status int
			for status == TransferOK {
				var n int
				n, status, err = handles.Read(h, buf)
				got = append(got, buf[:n]...)
			}
			if status != TransferFailed || err == nil {
				t.Fatalf("ended with status %d, %v", status, err)
			}
			if len(got) != 600 || got[599] != payloadByte(599) {
				t.Errorf("delivered %d bytes", len(got))
			}
			if n, status, again := handles.Read(h, buf); n != 0 || status != TransferFailed || !errors.Is(again, err) {
				t.Errorf("a later read gave %d, status %d, %v", n, status, again)
			}
			_, _ = handles.Close(h)
			if source.closed != 1 {
				t.Errorf("reader closed %d times", source.closed)
			}
		})
	}
}

type stuck struct{}

func (stuck) Read([]byte) (int, error) { return 0, nil }
func (stuck) Close() error             { return nil }

func TestReaderMakingNoProgressFails(t *testing.T) {
	_, handles := mounted(&transferDriver{reader: stuck{}})
	h, _ := handles.OpenRead(1, "/f")
	if _, status, err := handles.Read(h, make([]byte, 8)); status != TransferFailed || !errors.Is(err, io.ErrNoProgress) {
		t.Errorf("status %d, %v", status, err)
	}
	if n, status, _ := handles.Read(h, nil); n != 0 || status != TransferFailed {
		t.Errorf("empty read of a failed download: %d, status %d", n, status)
	}
}

// A failed write is never committed: Commit aborts and reports it.
func TestFailedUploadIsNotPublished(t *testing.T) {
	boom := errors.New("disk full")
	for name, target := range map[string]*stagedSink{
		"write error": {sink{writeErr: boom}},
		"short write": {sink{short: true}},
	} {
		t.Run(name, func(t *testing.T) {
			_, handles := mounted(&transferDriver{writer: target})
			h, _ := handles.OpenWrite(1, "/f")
			status, writeErr := handles.Write(h, []byte("payload"))
			if status != TransferFailed || writeErr == nil {
				t.Fatalf("write: status %d, %v", status, writeErr)
			}
			if _, again := handles.Write(h, []byte("more")); !errors.Is(again, writeErr) {
				t.Errorf("a later write gave %v", again)
			}
			status, err := handles.Commit(h)
			if status != TransferFailed || !errors.Is(err, writeErr) {
				t.Errorf("commit: status %d, %v", status, err)
			}
			if target.aborted != 1 || target.closed != 0 {
				t.Errorf("aborted %d, closed %d", target.aborted, target.closed)
			}
		})
	}
}

func TestCommitReportsTheDriversFailureAndReleases(t *testing.T) {
	boom := errors.New("rejected")
	target := &sink{closeErr: boom}
	_, handles := mounted(&transferDriver{writer: target})
	h, _ := handles.OpenWrite(1, "/f")
	if status, err := handles.Commit(h); status != TransferFailed || !errors.Is(err, boom) {
		t.Errorf("commit: status %d, %v", status, err)
	}
	if status, err := handles.Commit(h); status != TransferFailed || !errors.Is(err, ErrTransferClosed) {
		t.Errorf("second commit: status %d, %v", status, err)
	}
}

// Abort tells apart an upload nothing was sent of from one that may have
// left part of itself behind.
func TestAbortSaysWhetherTheRemoteFileIsUntouched(t *testing.T) {
	staged := &stagedSink{}
	_, handles := mounted(&transferDriver{writer: staged})
	h, _ := handles.OpenWrite(1, "/f")
	if status, err := handles.Abort(h); status != TransferOK || err != nil {
		t.Errorf("staged abort: status %d, %v", status, err)
	}
	if staged.aborted != 1 || staged.closed != 0 {
		t.Errorf("aborted %d, closed %d", staged.aborted, staged.closed)
	}

	live := &sink{}
	_, handles = mounted(&transferDriver{writer: live})
	h, _ = handles.OpenWrite(1, "/f")
	if status, err := handles.Abort(h); status != TransferPartial || !errors.Is(err, ErrPartialWrite) {
		t.Errorf("live abort: status %d, %v", status, err)
	}
	if live.closed != 1 {
		t.Errorf("closed %d", live.closed)
	}
	if status, _ := handles.Abort(h); status != TransferFailed {
		t.Errorf("second abort: status %d", status)
	}
}

// An operation of the wrong direction is refused and leaves the transfer open.
func TestWrongDirectionLeavesTheTransferOpen(t *testing.T) {
	source, target := &generated{size: 10}, &sink{}
	_, handles := mounted(&transferDriver{reader: source, writer: target})
	down, _ := handles.OpenRead(1, "/f")
	up, _ := handles.OpenWrite(1, "/g")
	_, _, readErr := handles.Read(up, make([]byte, 4))
	_, writeErr := handles.Write(down, []byte("x"))
	_, commitErr := handles.Commit(down)
	_, closeErr := handles.Close(up)
	for i, err := range []error{readErr, writeErr, commitErr, closeErr} {
		if !errors.Is(err, ErrWrongDirection) {
			t.Errorf("operation %d: %v", i, err)
		}
	}
	if _, status, _ := handles.Read(down, make([]byte, 4)); status != TransferOK {
		t.Error("the download did not stay open")
	}
	if status, _ := handles.Commit(up); status != TransferOK {
		t.Error("the upload did not stay open")
	}
	if status, _ := handles.Abort(down); status != TransferOK || source.closed != 1 {
		t.Errorf("abort of a download: status %d, closed %d", status, source.closed)
	}
}

func TestOpenFailures(t *testing.T) {
	boom := errors.New("no such file")
	_, handles := mounted(&transferDriver{openErr: boom})
	if h, err := handles.OpenRead(1, "/f"); h != 0 || !errors.Is(err, boom) {
		t.Errorf("read open: %d, %v", h, err)
	}
	if h, err := handles.OpenWrite(1, "/f"); h != 0 || !errors.Is(err, boom) {
		t.Errorf("write open: %d, %v", h, err)
	}
	if h, err := handles.OpenRead(2, "/f"); h != 0 || !errors.Is(err, ErrMountNotFound) {
		t.Errorf("read open of no mount: %d, %v", h, err)
	}
	if h, err := handles.OpenWrite(2, "/f"); h != 0 || !errors.Is(err, ErrMountNotFound) {
		t.Errorf("write open of no mount: %d, %v", h, err)
	}
	if _, status, err := handles.Read(99, nil); status != TransferFailed || !errors.Is(err, ErrTransferClosed) {
		t.Errorf("read of no handle: %d, %v", status, err)
	}
	if status, _ := handles.Close(99); status != TransferFailed {
		t.Errorf("close of no handle: %d", status)
	}
}

// Ending a mount, whichever way, abandons its open transfers before the
// driver is unmounted: nothing is committed, and every later operation says
// why.
func TestEndingAMountAbandonsItsTransfers(t *testing.T) {
	for name, end := range map[string]func(*MountManager){
		"unmount": func(m *MountManager) { _ = m.Unmount(context.Background(), 1) },
		"attach":  func(m *MountManager) { m.Attach(1, &transferDriver{}) },
		"detach":  func(m *MountManager) { m.DetachAll() },
	} {
		t.Run(name, func(t *testing.T) {
			source, staged := &generated{size: 100}, &stagedSink{}
			driver := &transferDriver{reader: source, writer: staged}
			driver.observeAtUnmount = func() int { return source.closed + staged.aborted }
			m, handles := mounted(driver)
			down, _ := handles.OpenRead(1, "/f")
			up, _ := handles.OpenWrite(1, "/g")

			end(m)

			if source.closed != 1 || staged.aborted != 1 || staged.closed != 0 {
				t.Fatalf("reader closed %d, upload aborted %d and committed %d", source.closed, staged.aborted, staged.closed)
			}
			if name == "unmount" && driver.closedAtUnmount != 2 {
				t.Errorf("%d transfers were over when the driver was unmounted", driver.closedAtUnmount)
			}
			if _, status, err := handles.Read(down, make([]byte, 4)); status != TransferFailed || !errors.Is(err, ErrTransferEnded) {
				t.Errorf("read: %d, %v", status, err)
			}
			if _, err := handles.Write(up, []byte("x")); !errors.Is(err, ErrTransferEnded) {
				t.Errorf("write: %v", err)
			}
			if status, err := handles.Close(down); status != TransferOK {
				t.Errorf("close: %d, %v", status, err)
			}
			if status, err := handles.Commit(up); status != TransferFailed || !errors.Is(err, ErrTransferEnded) {
				t.Errorf("commit: %d, %v", status, err)
			}
			if source.closed != 1 || staged.aborted != 1 {
				t.Errorf("released twice: %d, %d", source.closed, staged.aborted)
			}
		})
	}
}

// An abandoned live upload still says it may be partly written.
func TestAbortAfterUnmountReportsAPartialWrite(t *testing.T) {
	m, handles := mounted(&transferDriver{writer: &sink{}})
	h, _ := handles.OpenWrite(1, "/g")
	if err := m.Unmount(context.Background(), 1); err != nil {
		t.Fatal(err)
	}
	if status, err := handles.Abort(h); status != TransferPartial {
		t.Errorf("abort: %d, %v", status, err)
	}
}

// Unmount waits for a write in progress, then abandons the upload.
func TestUnmountWaitsForAWriteInProgress(t *testing.T) {
	target := &stagedSink{sink{block: make(chan struct{}), writing: make(chan struct{})}}
	m, handles := mounted(&transferDriver{writer: target})
	h, _ := handles.OpenWrite(1, "/g")
	wrote := make(chan error, 1)
	go func() {
		_, err := handles.Write(h, []byte{payloadByte(0)})
		wrote <- err
	}()
	<-target.writing
	unmounted := make(chan error, 1)
	go func() { unmounted <- m.Unmount(context.Background(), 1) }()
	select {
	case <-unmounted:
		t.Fatal("unmounted under a write")
	case <-time.After(50 * time.Millisecond):
	}
	close(target.block)
	if err := <-wrote; err != nil {
		t.Errorf("write: %v", err)
	}
	if err := <-unmounted; err != nil {
		t.Fatal(err)
	}
	if target.aborted != 1 || target.at != 1 {
		t.Errorf("aborted %d after %d bytes", target.aborted, target.at)
	}
}

// A transfer that opens as its mount ends is released, not left behind.
func TestTransferOpenedOnAnEndedMountIsReleased(t *testing.T) {
	var set transferSet
	set.end()
	if set.add(&Transfer{set: &set}) {
		t.Error("an ended mount took a transfer")
	}
}

func TestTransferWriteCopiesTheCallersBuffer(t *testing.T) {
	var kept bytes.Buffer
	_, handles := mounted(&transferDriver{writer: nopCloser{&kept}})
	h, _ := handles.OpenWrite(1, "/g")
	data := []byte("caller owns this")
	if _, err := handles.Write(h, data); err != nil {
		t.Fatal(err)
	}
	clear(data)
	if kept.String() != "caller owns this" {
		t.Errorf("wrote %q", kept.String())
	}
}

type nopCloser struct{ io.Writer }

func (nopCloser) Close() error { return nil }
