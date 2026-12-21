// pkg/api/listing.go - Listing a directory a page at a time.
//
// ListDir returns a directory whole, which for a remote store can be any
// number of entries. ListDirFunc hands them over one at a time, and a Listing
// pulls them in batches. The C archives export a Listing as
// <prefix>_open_list, _list_next and _close_list.

package api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
)

// DirStreamer is implemented by drivers whose backend lists a directory a
// page at a time. ListDirFunc calls yield for each entry of the directory at
// path, holding no more than a page of them:
//
//   - entries arrive in the order the backend lists them, each reported once
//     where the backend can report one twice;
//   - an error from yield ends the listing at once, no further page is
//     requested, and the error is returned as it is;
//   - ctx is checked before each page is requested; its end ends the listing
//     with ctx.Err();
//   - a failure part-way is returned after the entries already yielded, so
//     only a nil return means the directory was listed whole.
//
// yield may use the driver, the same directory's children included.
type DirStreamer interface {
	ListDirFunc(ctx context.Context, mountID int, path string, yield func(FileInfo) error) error
}

// ListDirFunc lists the directory at path to yield, under DirStreamer's
// contract. A driver that is not a DirStreamer is listed whole with ListDir
// and then yielded: the same entries, but all of them in memory.
func ListDirFunc(ctx context.Context, driver Driver, mountID int, path string, yield func(FileInfo) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if streamer, ok := driver.(DirStreamer); ok {
		return streamer.ListDirFunc(ctx, mountID, path, yield)
	}
	entries, err := driver.ListDir(ctx, mountID, path)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := yield(entry); err != nil {
			return err
		}
	}
	return nil
}

// CollectDir gathers what list yields into a slice, for a DirStreamer's
// ListDir. A failed listing returns no entries.
func CollectDir(list func(yield func(FileInfo) error) error) ([]FileInfo, error) {
	var out []FileInfo
	err := list(func(entry FileInfo) error {
		out = append(out, entry)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// ListingBatch is the most entries one Listing.Next returns.
const ListingBatch = 1000

// Listing is one directory being listed in batches. Open one with
// MountManager.OpenListing and Close it. It is safe for concurrent use, and
// runs one operation at a time. Unmounting its mount, or replacing it, waits
// for the Next in progress and then ends the listing.
type Listing struct {
	set *transferSet

	mu      sync.Mutex
	cancel  context.CancelFunc
	entries chan FileInfo
	// failure is how the listing ended, set before entries is closed.
	failure error
	// final is what Next returns once the entries are exhausted.
	final   error
	done    bool
	revoked bool
}

// OpenListing starts listing path on the mount. A path that cannot be listed
// is reported by the first Next.
func (m *MountManager) OpenListing(mountID int, path string) (*Listing, error) {
	entry, release, ok := m.lease(mountID)
	if !ok {
		return nil, ErrMountNotFound
	}
	defer release()
	ctx, cancel := context.WithCancel(context.Background())
	l := &Listing{set: &entry.transfers, cancel: cancel, entries: make(chan FileInfo)}
	if !entry.transfers.add(l) {
		cancel()
		return nil, ErrTransferEnded
	}
	go l.produce(ctx, entry.driver, mountID, path)
	return l, nil
}

func (l *Listing) produce(ctx context.Context, driver Driver, mountID int, path string) {
	defer close(l.entries)
	defer func() {
		// A panic here would take the host process with it.
		if r := recover(); r != nil {
			l.failure = fmt.Errorf("panic while listing: %v", r)
		}
	}()
	l.failure = ListDirFunc(ctx, driver, mountID, path, func(entry FileInfo) error {
		select {
		case l.entries <- entry:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})
}

// Next returns up to limit of the next entries, and at most ListingBatch; a
// limit below one means ListingBatch. It returns io.EOF, with no entries, once
// the whole directory has been returned. A failure is returned after the
// entries that preceded it, and by every later call.
func (l *Listing) Next(limit int) ([]FileInfo, error) {
	l.set.gate.RLock()
	defer l.set.gate.RUnlock()
	l.mu.Lock()
	defer l.mu.Unlock()
	switch {
	case l.revoked:
		return nil, ErrTransferEnded
	case l.done:
		return nil, ErrTransferClosed
	case l.final != nil:
		return nil, l.final
	}
	if limit < 1 || limit > ListingBatch {
		limit = ListingBatch
	}
	var out []FileInfo
	for len(out) < limit {
		entry, ok := <-l.entries
		if !ok {
			l.final = io.EOF
			if l.failure != nil {
				l.final = l.failure
				// The driver's own io.EOF must not read as completion.
				if errors.Is(l.failure, io.EOF) {
					l.final = fmt.Errorf("listing failed: %w", io.ErrUnexpectedEOF)
				}
			}
			break
		}
		out = append(out, entry)
	}
	if len(out) > 0 {
		return out, nil
	}
	return nil, l.final
}

// Close ends the listing: no further page is requested. It waits for a
// request already in progress.
func (l *Listing) Close() error {
	l.set.gate.RLock()
	defer l.set.gate.RUnlock()
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.done {
		return ErrTransferClosed
	}
	l.done = true
	if !l.revoked {
		l.set.remove(l)
		l.stop()
	}
	return nil
}

// stop cancels the producer and waits for it to return. l.mu is held.
func (l *Listing) stop() {
	l.cancel()
	for range l.entries {
	}
}

func (l *Listing) abandon() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.revoked = true
	l.stop()
}

func (h *Handles) getListing(handle int64) (*Listing, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	l, ok := h.listings[handle]
	if !ok {
		return nil, ErrTransferClosed
	}
	return l, nil
}

// OpenList opens a listing and returns its handle, never 0.
func (h *Handles) OpenList(mountID int, path string) (int64, error) {
	l, err := h.manager.OpenListing(mountID, path)
	if err != nil {
		return 0, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.last++
	h.listings[h.last] = l
	return h.last, nil
}

// ListNext is Listing.Next with a C status: TransferOK with entries,
// TransferEnd, or TransferFailed.
func (h *Handles) ListNext(handle int64, limit int) ([]FileInfo, int, error) {
	l, err := h.getListing(handle)
	if err != nil {
		return nil, TransferFailed, err
	}
	entries, err := l.Next(limit)
	switch {
	case err == nil:
		return entries, TransferOK, nil
	case err == io.EOF:
		return nil, TransferEnd, nil
	}
	return nil, TransferFailed, err
}

// CloseList ends a listing and releases its handle.
func (h *Handles) CloseList(handle int64) (int, error) {
	l, err := h.getListing(handle)
	if err != nil {
		return TransferFailed, err
	}
	h.mu.Lock()
	delete(h.listings, handle)
	h.mu.Unlock()
	if err := l.Close(); err != nil {
		return TransferFailed, err
	}
	return TransferOK, nil
}
