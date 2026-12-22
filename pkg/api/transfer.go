// pkg/api/transfer.go - Streaming file transfers.
//
// A transfer is one open file, read or written a caller's buffer at a time,
// so that neither this library nor its caller holds the file whole. The C
// archives export it as <prefix>_open_read, _read, _open_write, _write,
// _commit, _abort and _close; the archives that mount WebDAV add
// <prefix>_open_write_if and _commit_if, whose upload replaces the file only if
// it is still at a revision (see conditional.go).

package api

import (
	"context"
	"errors"
	"io"
	"sync"
)

// TransferChunk is the most a transfer holds of a file's contents: one read
// returns at most this much, and a longer write is passed on in pieces.
const TransferChunk = 256 << 10

var (
	// ErrPartialWrite reports that an upload was abandoned after bytes may
	// have reached the remote file: it may be missing, shorter or unchanged.
	ErrPartialWrite = errors.New("upload abandoned: the remote file may be partly written")

	// ErrTransferEnded reports a transfer whose mount was unmounted or
	// replaced while it was open.
	ErrTransferEnded = errors.New("transfer ended: its mount was unmounted or replaced")

	// ErrTransferClosed reports a transfer already committed, aborted or
	// closed, or a number that names none.
	ErrTransferClosed = errors.New("no such open transfer")

	// ErrWrongDirection reports a read of an upload, or a write, commit of a
	// download, or a close of an upload, which must be committed or aborted.
	ErrWrongDirection = errors.New("the transfer was not opened for this operation")

	// ErrNotConditional reports Handles.CommitIf given an upload opened
	// without a condition. It stays open: nothing is published.
	ErrNotConditional = errors.New("the upload was not opened with a revision condition")
)

// Aborter is implemented by a writer that can discard its upload before it
// reaches the server. A nil return means the remote path is as it was before
// CreateFile.
//
// FTP, SFTP and SMB write into the remote file itself, with no staging: an
// aborted upload, and equally one whose commit fails, can leave a truncated
// file where the old one was.
type Aborter interface {
	Abort() error
}

// AbortWrite abandons the upload writer was returned for. It returns nil when
// the remote file is untouched, and an error wrapping ErrPartialWrite when it
// may not be: a writer that sends bytes as they are written cannot take them
// back.
func AbortWrite(writer io.WriteCloser) error {
	if aborter, ok := writer.(Aborter); ok {
		return aborter.Abort()
	}
	return errors.Join(ErrPartialWrite, writer.Close())
}

// openOnMount is something a caller holds open on a mount: a transfer or a
// listing. abandon releases it because its mount is ending.
type openOnMount interface{ abandon() }

// transferSet is what is open on one mount. Operations on its members hold
// gate for reading; ending the mount holds it for writing, so nothing is torn
// down under an operation.
type transferSet struct {
	gate sync.RWMutex

	mu    sync.Mutex
	ended bool
	open  map[openOnMount]struct{}
}

// add records t, unless the mount has already ended.
func (s *transferSet) add(t openOnMount) bool {
	s.gate.RLock()
	defer s.gate.RUnlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ended {
		return false
	}
	if s.open == nil {
		s.open = make(map[openOnMount]struct{})
	}
	s.open[t] = struct{}{}
	return true
}

func (s *transferSet) remove(t openOnMount) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.open, t)
}

// end waits for the operations in progress, then abandons everything open:
// downloads are closed, listings stopped, and uploads aborted, never
// committed.
func (s *transferSet) end() {
	s.gate.Lock()
	defer s.gate.Unlock()
	s.mu.Lock()
	open := s.open
	s.open, s.ended = nil, true
	s.mu.Unlock()
	for t := range open {
		t.abandon()
	}
}

func (t *Transfer) abandon() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.revoked = true
	t.abandoned = t.release()
}

// Transfer is one file open for reading or for writing. Open one with
// MountManager.OpenReader or OpenWriter. It is safe for concurrent use,
// and runs one operation at a time.
//
// A transfer does not hold its mount: unmounting the mount, or replacing it,
// waits for the operation in progress and then abandons the transfer, whose
// later operations return ErrTransferEnded.
type Transfer struct {
	set       *transferSet
	uploading bool
	driver    Driver
	path      string
	// conditional is an upload OpenWriterIfMatch opened: committing it is
	// subject to the revision it was opened with.
	conditional bool

	mu     sync.Mutex
	reader io.ReadCloser  // nil once closed
	writer io.WriteCloser // nil once closed
	chunk  []byte
	// err is the first failure; every later read, write or commit returns it.
	err      error
	complete bool // a download that reached its end and closed cleanly
	done     bool // committed, aborted or closed by the caller
	revoked  bool
	// abandoned is what abandoning a revoked transfer reported.
	abandoned error
}

// begin locks the transfer for one operation of the given direction.
func (t *Transfer) begin(uploading bool) (func(), error) {
	t.set.gate.RLock()
	t.mu.Lock()
	unlock := func() {
		t.mu.Unlock()
		t.set.gate.RUnlock()
	}
	var err error
	switch {
	case t.revoked:
		err = ErrTransferEnded
	case t.done:
		err = ErrTransferClosed
	case t.uploading != uploading:
		err = ErrWrongDirection
	}
	if err != nil {
		unlock()
		return nil, err
	}
	return unlock, nil
}

func (t *Transfer) buffer(n int) []byte {
	if t.chunk == nil {
		t.chunk = make([]byte, TransferChunk)
	}
	return t.chunk[:min(n, len(t.chunk))]
}

// Read reads the next bytes of a download into p, at most TransferChunk of
// them. It returns io.EOF, with no bytes, only when the whole file has been
// delivered and the driver's reader closed without error. After any other
// error the bytes already delivered are a prefix of the file, never the file.
func (t *Transfer) Read(p []byte) (int, error) {
	unlock, err := t.begin(false)
	if err != nil {
		return 0, err
	}
	defer unlock()
	switch {
	case t.err != nil:
		return 0, t.err
	case t.complete:
		return 0, io.EOF
	case len(p) == 0:
		return 0, nil
	}
	buf := t.buffer(len(p))
	for empty := 0; ; empty++ {
		n, err := t.reader.Read(buf)
		copy(p, buf[:n])
		// Only io.EOF itself ends a download cleanly: a body cut short of
		// its length is io.ErrUnexpectedEOF, a failure.
		switch {
		case err == io.EOF:
			closeErr := t.reader.Close()
			t.reader = nil
			if closeErr != nil {
				t.err = closeErr
			} else {
				t.complete = true
			}
		case err != nil:
			t.err = err
		case n == 0:
			if empty < 100 {
				continue
			}
			t.err = io.ErrNoProgress
		}
		switch {
		case n > 0:
			return n, nil
		case t.err != nil:
			return 0, t.err
		}
		return 0, io.EOF
	}
}

// ReadAt reads up to len(p) bytes of the download starting at offset,
// using the driver's RangeReader capability without disturbing the
// sequential Read position. It returns io.EOF only when no bytes remain
// before the requested end. A driver without the capability returns
// ErrNotSupported.
func (t *Transfer) ReadAt(offset int64, p []byte) (int, error) {
	unlock, err := t.begin(false)
	if err != nil {
		return 0, err
	}
	defer unlock()
	if t.err != nil {
		return 0, t.err
	}
	if len(p) == 0 {
		return 0, nil
	}
	if t.driver == nil {
		return 0, ErrNotSupported
	}
	data, err := ReadAt(context.Background(), t.driver, t.path, offset, int64(len(p)))
	if err != nil {
		if err == io.EOF {
			return 0, io.EOF
		}
		return 0, err
	}
	n := copy(p, data)
	if n == 0 {
		return 0, io.EOF
	}
	return n, nil
}

// Write sends all of p to an upload, or fails. A failed upload cannot be
// committed.
func (t *Transfer) Write(p []byte) error {
	unlock, err := t.begin(true)
	if err != nil {
		return err
	}
	defer unlock()
	if t.err != nil {
		return t.err
	}
	for len(p) > 0 {
		// The driver is handed a copy: p may be a caller's C buffer.
		buf := t.buffer(len(p))
		copy(buf, p)
		n, err := t.writer.Write(buf)
		if err == nil && n != len(buf) {
			err = io.ErrShortWrite
		}
		if err != nil {
			t.err = err
			return err
		}
		p = p[len(buf):]
	}
	return nil
}

// refuse records that an operation of the given direction was asked for with
// arguments it cannot be given, and returns the error to report. It fails the
// transfer as any failed operation does: what an upload was not sent must not
// be missing from a file it publishes.
func (t *Transfer) refuse(uploading bool, cause error) error {
	unlock, err := t.begin(uploading)
	if err != nil {
		return err
	}
	defer unlock()
	if t.err == nil {
		t.err = cause
	}
	return t.err
}

// Commit publishes an upload and ends the transfer, whatever it returns. Only
// a nil return means the file was written. An upload whose Write failed is
// aborted instead, and Commit returns that failure. After any failure on FTP,
// SFTP or SMB the remote path may hold a truncated file; see Aborter.
// An upload opened with OpenWriterIfMatch returns ErrPreconditionFailed,
// having changed nothing, when the file is no longer at its revision.
func (t *Transfer) Commit() error {
	_, err := t.CommitRevision()
	return err
}

// CommitRevision is Commit, returning on success the revision of the state the
// upload wrote, when it was opened with OpenWriterIfMatch and its driver can
// establish it. It is "" otherwise (see WriteFileIfMatchRevision), and always
// "" with an error.
func (t *Transfer) CommitRevision() (string, error) {
	unlock, err := t.begin(true)
	if err != nil {
		return "", err
	}
	defer unlock()
	t.done = true
	t.set.remove(t)
	if t.err != nil {
		return "", errors.Join(t.err, t.release())
	}
	writer := t.writer
	t.writer, t.chunk = nil, nil
	if err := writer.Close(); err != nil {
		return "", err
	}
	if reporter, ok := writer.(RevisionWriter); ok && t.conditional {
		return reporter.Revision(), nil
	}
	return "", nil
}

// Close ends a download. An upload is refused with ErrWrongDirection and
// stays open: it must be committed or aborted.
func (t *Transfer) Close() error {
	if t.uploading {
		return ErrWrongDirection
	}
	return t.Abort()
}

// Abort ends the transfer without publishing anything. For an upload it
// returns nil when the remote file is untouched and an error wrapping
// ErrPartialWrite when it may not be, including when the mount's end already
// abandoned it.
func (t *Transfer) Abort() error {
	t.set.gate.RLock()
	defer t.set.gate.RUnlock()
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.done {
		return ErrTransferClosed
	}
	t.done = true
	if t.revoked {
		return t.abandoned
	}
	t.set.remove(t)
	return t.release()
}

// release closes or aborts what is still open. t.mu is held.
func (t *Transfer) release() error {
	reader, writer := t.reader, t.writer
	t.reader, t.writer, t.chunk = nil, nil, nil
	switch {
	case writer != nil:
		return AbortWrite(writer)
	case reader != nil:
		return reader.Close()
	}
	return nil
}

// OpenReader opens path on the mount for a streaming download. The handle
// also accepts random-access reads through ReadAt when its driver supports
// the RangeReader capability.
func (m *MountManager) OpenReader(mountID int, path string) (*Transfer, error) {
	entry, release, ok := m.lease(mountID)
	if !ok {
		return nil, ErrMountNotFound
	}
	defer release()
	reader, err := entry.driver.OpenFile(context.Background(), path)
	if err != nil {
		return nil, err
	}
	t := &Transfer{set: &entry.transfers, reader: reader, driver: entry.driver, path: path}
	if !entry.transfers.add(t) {
		return nil, errors.Join(ErrTransferEnded, reader.Close())
	}
	return t, nil
}

// OpenWriter opens path on the mount for a streaming upload.
func (m *MountManager) OpenWriter(mountID int, path string) (*Transfer, error) {
	entry, release, ok := m.lease(mountID)
	if !ok {
		return nil, ErrMountNotFound
	}
	defer release()
	writer, err := entry.driver.CreateFile(context.Background(), path)
	if err != nil {
		return nil, err
	}
	t := &Transfer{set: &entry.transfers, uploading: true, writer: writer}
	if !entry.transfers.add(t) {
		return nil, errors.Join(ErrTransferEnded, AbortWrite(writer))
	}
	return t, nil
}

// OpenWriterIfMatch opens path for a streaming upload that replaces the file
// only if it is still at revision when it is committed, or, with an empty
// revision, only if no file is there. It returns ErrConditionNotSupported,
// having sent nothing, when the mount's driver cannot have that enforced.
func (m *MountManager) OpenWriterIfMatch(mountID int, path, revision string) (*Transfer, error) {
	entry, release, ok := m.lease(mountID)
	if !ok {
		return nil, ErrMountNotFound
	}
	defer release()
	conditional, ok := entry.driver.(ConditionalDriver)
	if !ok {
		return nil, ErrConditionNotSupported
	}
	writer, err := conditional.CreateFileIfMatch(path, revision)
	if err != nil {
		return nil, err
	}
	t := &Transfer{set: &entry.transfers, uploading: true, conditional: true, writer: writer}
	if !entry.transfers.add(t) {
		return nil, errors.Join(ErrTransferEnded, AbortWrite(writer))
	}
	return t, nil
}

// Statuses the C archives' transfer exports return.
const (
	TransferOK     = 0
	TransferFailed = 1
	// TransferEnd is _read's status once the whole file has been delivered.
	TransferEnd = 2
	// TransferPartial is _abort's status when the remote file may be partly
	// written.
	TransferPartial = 2
	// TransferUnsupported is _read_at's status when the driver has no
	// RangeReader capability.
	TransferUnsupported = 3
)

// Handles numbers open transfers for callers that cannot hold a Go pointer.
// A number is never reused.
type Handles struct {
	manager *MountManager

	mu       sync.Mutex
	last     int64
	open     map[int64]*Transfer
	listings map[int64]*Listing
}

// NewHandles numbers transfers on the mounts of manager.
func NewHandles(manager *MountManager) *Handles {
	return &Handles{
		manager:  manager,
		open:     make(map[int64]*Transfer),
		listings: make(map[int64]*Listing),
	}
}

func (h *Handles) put(t *Transfer, err error) (int64, error) {
	if err != nil {
		return 0, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.last++
	h.open[h.last] = t
	return h.last, nil
}

func (h *Handles) get(handle int64) (*Transfer, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	t, ok := h.open[handle]
	if !ok {
		return nil, ErrTransferClosed
	}
	return t, nil
}

func (h *Handles) forget(handle int64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.open, handle)
}

// OpenRead opens a download and returns its handle, never 0.
func (h *Handles) OpenRead(mountID int, path string) (int64, error) {
	return h.put(h.manager.OpenReader(mountID, path))
}

// OpenWrite opens an upload and returns its handle, never 0.
func (h *Handles) OpenWrite(mountID int, path string) (int64, error) {
	return h.put(h.manager.OpenWriter(mountID, path))
}

// OpenWriteIf opens a conditional upload and returns its handle, never 0.
func (h *Handles) OpenWriteIf(mountID int, path, revision string) (int64, error) {
	return h.put(h.manager.OpenWriterIfMatch(mountID, path, revision))
}

// CommitIf commits an upload OpenWriteIf opened, returning the revision it
// wrote as Transfer.CommitRevision does, and releases its handle. A handle that
// names anything else is left open.
func (h *Handles) CommitIf(handle int64) (string, error) {
	t, err := h.get(handle)
	if err != nil {
		return "", err
	}
	if !t.uploading {
		return "", ErrWrongDirection
	}
	if !t.conditional {
		return "", ErrNotConditional
	}
	defer h.forget(handle)
	return t.CommitRevision()
}

// Read is Transfer.Read with a C status: TransferOK with n bytes,
// TransferEnd, or TransferFailed.
func (h *Handles) Read(handle int64, p []byte) (n, status int, err error) {
	t, err := h.get(handle)
	if err != nil {
		return 0, TransferFailed, err
	}
	n, err = t.Read(p)
	switch {
	case err == nil:
		return n, TransferOK, nil
	case err == io.EOF:
		return n, TransferEnd, nil
	}
	return n, TransferFailed, err
}

// ReadAt is Transfer.ReadAt with a C status: TransferOK with n bytes,
// TransferEnd at or past the end of the file, TransferUnsupported when the
// driver has no RangeReader capability, or TransferFailed.
func (h *Handles) ReadAt(handle, offset int64, p []byte) (n, status int, err error) {
	t, err := h.get(handle)
	if err != nil {
		return 0, TransferFailed, err
	}
	n, err = t.ReadAt(offset, p)
	switch {
	case err == nil:
		return n, TransferOK, nil
	case err == io.EOF:
		return 0, TransferEnd, nil
	case errors.Is(err, ErrNotSupported):
		return 0, TransferUnsupported, err
	}
	return 0, TransferFailed, err
}

// Write is Transfer.Write with a C status.
func (h *Handles) Write(handle int64, p []byte) (int, error) {
	t, err := h.get(handle)
	if err == nil {
		err = t.Write(p)
	}
	if err != nil {
		return TransferFailed, err
	}
	return TransferOK, nil
}

// RefuseRead fails a download whose read was refused for its arguments, and
// returns the status to report.
func (h *Handles) RefuseRead(handle int64, cause error) (int, error) {
	return h.refuse(handle, false, cause)
}

// RefuseWrite fails an upload whose write was refused for its arguments, and
// returns the status to report.
func (h *Handles) RefuseWrite(handle int64, cause error) (int, error) {
	return h.refuse(handle, true, cause)
}

func (h *Handles) refuse(handle int64, uploading bool, cause error) (int, error) {
	t, err := h.get(handle)
	if err == nil {
		err = t.refuse(uploading, cause)
	}
	return TransferFailed, err
}

// Commit commits an upload and releases its handle. A handle that names a
// download is left open.
func (h *Handles) Commit(handle int64) (int, error) {
	t, err := h.get(handle)
	if err != nil {
		return TransferFailed, err
	}
	err = t.Commit()
	if !errors.Is(err, ErrWrongDirection) {
		h.forget(handle)
	}
	if err != nil {
		return TransferFailed, err
	}
	return TransferOK, nil
}

// Abort abandons a transfer and releases its handle: TransferOK when the
// remote file is untouched, TransferPartial when it may be partly written.
func (h *Handles) Abort(handle int64) (int, error) {
	t, err := h.get(handle)
	if err != nil {
		return TransferFailed, err
	}
	err = t.Abort()
	h.forget(handle)
	switch {
	case err == nil:
		return TransferOK, nil
	case errors.Is(err, ErrPartialWrite):
		return TransferPartial, err
	}
	return TransferFailed, err
}

// Close ends a download and releases its handle. A handle that names an
// upload is left open.
func (h *Handles) Close(handle int64) (int, error) {
	t, err := h.get(handle)
	if err != nil {
		return TransferFailed, err
	}
	err = t.Close()
	if !errors.Is(err, ErrWrongDirection) {
		h.forget(handle)
	}
	if err != nil {
		return TransferFailed, err
	}
	return TransferOK, nil
}
