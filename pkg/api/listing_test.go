package api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"runtime"
	"sync/atomic"
	"testing"
)

// pagedDriver lists total entries, made up a page at a time and never held
// together, and counts the pages it was asked for.
type pagedDriver struct {
	statsDriver
	total, page int
	failAfter   int // pages listed before failure, when failure is set
	failure     error
	pages       atomic.Int64
	running     atomic.Int64
	unmounted   atomic.Bool
	busyAtEnd   atomic.Bool
}

func (d *pagedDriver) Unmount(context.Context, int) error {
	d.unmounted.Store(true)
	d.busyAtEnd.Store(d.running.Load() != 0)
	return nil
}

func (d *pagedDriver) ListDirFunc(ctx context.Context, _ int, _ string, yield func(FileInfo) error) error {
	d.running.Add(1)
	defer d.running.Add(-1)
	for first := 0; first < d.total; first += d.page {
		if err := ctx.Err(); err != nil {
			return err
		}
		if d.failure != nil && int(d.pages.Load()) == d.failAfter {
			return d.failure
		}
		d.pages.Add(1)
		page := make([]FileInfo, min(d.page, d.total-first))
		for i := range page {
			page[i] = FileInfo{Name: fmt.Sprintf("entry-%09d", first+i), Size: int64(first + i)}
		}
		for _, entry := range page {
			if err := yield(entry); err != nil {
				return err
			}
		}
	}
	return nil
}

var errEnough = errors.New("enough")

func TestStoppingEarlyAsksForNoFurtherPage(t *testing.T) {
	driver := &pagedDriver{total: 100_000, page: 1000}
	seen := 0
	err := ListDirFunc(context.Background(), driver, 1, "/", func(FileInfo) error {
		if seen++; seen == 5 {
			return errEnough
		}
		return nil
	})
	if err != errEnough || seen != 5 || driver.pages.Load() != 1 {
		t.Errorf("err %v after %d entries and %d pages", err, seen, driver.pages.Load())
	}

	driver = &pagedDriver{total: 100_000, page: 1000}
	m, handles := mounted(driver)
	h, err := handles.OpenList(1, "/")
	if err != nil {
		t.Fatal(err)
	}
	entries, status, err := handles.ListNext(h, 10)
	if status != TransferOK || len(entries) != 10 || entries[9].Size != 9 {
		t.Fatalf("next: %d entries, status %d, %v", len(entries), status, err)
	}
	if status, err := handles.CloseList(h); status != TransferOK {
		t.Fatalf("close: %v", err)
	}
	if driver.pages.Load() != 1 || driver.running.Load() != 0 {
		t.Errorf("%d pages asked for, %d listings still running", driver.pages.Load(), driver.running.Load())
	}
	if err := m.Unmount(context.Background(), 1); err != nil {
		t.Fatal(err)
	}
}

func TestListingReturnsEveryEntryInBatches(t *testing.T) {
	driver := &pagedDriver{total: 2503, page: 1000}
	_, handles := mounted(driver)
	h, _ := handles.OpenList(1, "/")
	var sizes []int
	var next int64
	for {
		entries, status, err := handles.ListNext(h, 0)
		if status == TransferEnd {
			break
		}
		if status != TransferOK {
			t.Fatal(err)
		}
		for _, e := range entries {
			if e.Size != next {
				t.Fatalf("entry %d arrived at %d", e.Size, next)
			}
			next++
		}
		sizes = append(sizes, len(entries))
	}
	if next != 2503 || fmt.Sprint(sizes) != "[1000 1000 503]" {
		t.Errorf("%d entries in batches of %v", next, sizes)
	}
	if _, status, _ := handles.ListNext(h, 5000); status != TransferEnd {
		t.Errorf("after the end: status %d", status)
	}
	_, _ = handles.CloseList(h)
	if _, status, err := handles.ListNext(h, 1); status != TransferFailed || !errors.Is(err, ErrTransferClosed) {
		t.Errorf("after close: status %d, %v", status, err)
	}
	if status, _ := handles.CloseList(h); status != TransferFailed {
		t.Errorf("second close: status %d", status)
	}
}

// A failure part-way arrives after the entries before it, and never reads as
// the end -- the driver's own io.EOF included.
func TestListingFailurePartWay(t *testing.T) {
	boom := errors.New("page lost")
	for _, failure := range []error{boom, io.EOF} {
		driver := &pagedDriver{total: 30, page: 10, failAfter: 2, failure: failure}
		_, handles := mounted(driver)
		h, _ := handles.OpenList(1, "/")
		entries, status, err := handles.ListNext(h, 0)
		if status != TransferOK || len(entries) != 20 {
			t.Fatalf("%v: %d entries, status %d, %v", failure, len(entries), status, err)
		}
		for range 2 {
			entries, status, err = handles.ListNext(h, 0)
			if status != TransferFailed || len(entries) != 0 || err == nil || err == io.EOF {
				t.Errorf("%v: status %d, %v", failure, status, err)
			}
		}
		_, _ = handles.CloseList(h)
	}
}

type panicking struct{ statsDriver }

func (panicking) ListDir(context.Context, int, string) ([]FileInfo, error) { panic("bad reply") }

func TestListingSurvivesADriverPanic(t *testing.T) {
	_, handles := mounted(&panicking{})
	h, _ := handles.OpenList(1, "/")
	if _, status, err := handles.ListNext(h, 1); status != TransferFailed || err == nil {
		t.Errorf("status %d, %v", status, err)
	}
	_, _ = handles.CloseList(h)
}

func TestUnmountEndsAnOpenListing(t *testing.T) {
	driver := &pagedDriver{total: 100_000, page: 100}
	m, handles := mounted(driver)
	h, _ := handles.OpenList(1, "/")
	if _, status, err := handles.ListNext(h, 3); status != TransferOK {
		t.Fatal(err)
	}
	if err := m.Unmount(context.Background(), 1); err != nil {
		t.Fatal(err)
	}
	if driver.busyAtEnd.Load() || driver.pages.Load() != 1 {
		t.Errorf("listing still running at unmount: %v; pages %d", driver.busyAtEnd.Load(), driver.pages.Load())
	}
	if _, status, err := handles.ListNext(h, 3); status != TransferFailed || !errors.Is(err, ErrTransferEnded) {
		t.Errorf("next: status %d, %v", status, err)
	}
	if status, err := handles.CloseList(h); status != TransferOK {
		t.Errorf("close: %v", err)
	}
	if _, err := handles.OpenList(1, "/"); !errors.Is(err, ErrMountNotFound) {
		t.Errorf("open on no mount: %v", err)
	}
}

func TestCancellingEndsAListing(t *testing.T) {
	driver := &pagedDriver{total: 1000, page: 10}
	ctx, cancel := context.WithCancel(context.Background())
	seen := 0
	err := ListDirFunc(ctx, driver, 1, "/", func(FileInfo) error {
		if seen++; seen == 10 {
			cancel()
		}
		return nil
	})
	if !errors.Is(err, context.Canceled) || driver.pages.Load() != 1 {
		t.Errorf("err %v after %d pages", err, driver.pages.Load())
	}
	if err := ListDirFunc(ctx, driver, 1, "/", nil); !errors.Is(err, context.Canceled) {
		t.Errorf("an already cancelled listing: %v", err)
	}
}

type sliceDriver struct {
	statsDriver
	entries []FileInfo
	err     error
}

func (d *sliceDriver) ListDir(context.Context, int, string) ([]FileInfo, error) {
	return d.entries, d.err
}

// A driver that cannot stream is listed whole and yielded.
func TestListDirFuncOverListDir(t *testing.T) {
	driver := &sliceDriver{entries: []FileInfo{{Name: "a"}, {Name: "b"}, {Name: "c"}}}
	got, err := CollectDir(func(yield func(FileInfo) error) error {
		return ListDirFunc(context.Background(), driver, 1, "/", yield)
	})
	if err != nil || len(got) != 3 || got[2].Name != "c" {
		t.Errorf("%v, %v", got, err)
	}
	seen := 0
	if err := ListDirFunc(context.Background(), driver, 1, "/", func(FileInfo) error {
		seen++
		return errEnough
	}); err != errEnough || seen != 1 {
		t.Errorf("%v after %d", err, seen)
	}
	ctx, cancel := context.WithCancel(context.Background())
	if err := ListDirFunc(ctx, driver, 1, "/", func(FileInfo) error { cancel(); return nil }); !errors.Is(err, context.Canceled) {
		t.Errorf("cancel: %v", err)
	}
	driver.err = errEnough
	got, err = CollectDir(func(yield func(FileInfo) error) error {
		return ListDirFunc(context.Background(), driver, 1, "/", yield)
	})
	if err != errEnough || got != nil {
		t.Errorf("a failed listing: %v, %v", got, err)
	}
}

// heapNow is the live heap after a collection.
func heapNow() int64 {
	runtime.GC()
	var stats runtime.MemStats
	runtime.ReadMemStats(&stats)
	return int64(stats.HeapAlloc)
}

// What a listing holds does not grow with the directory: a hundred times the
// entries leave the same live heap near the end, pushed or pulled.
func TestListingMemoryDoesNotGrowWithTheDirectory(t *testing.T) {
	const small, large = 10_000, 1_000_000
	const slack = 4 << 20
	held := func(total int, list func(*pagedDriver, func(index int64))) int64 {
		driver := &pagedDriver{total: total, page: 1000}
		before := heapNow()
		var peak int64
		list(driver, func(index int64) {
			if index == int64(total)-500 {
				peak = heapNow() - before
			}
		})
		if driver.pages.Load() != int64(total/1000) {
			t.Fatalf("%d pages for %d entries", driver.pages.Load(), total)
		}
		return peak
	}
	for name, list := range map[string]func(*pagedDriver, func(int64)){
		"callback": func(d *pagedDriver, at func(int64)) {
			if err := ListDirFunc(context.Background(), d, 1, "/", func(e FileInfo) error {
				at(e.Size)
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		},
		"batches": func(d *pagedDriver, at func(int64)) {
			_, handles := mounted(d)
			h, _ := handles.OpenList(1, "/")
			for {
				entries, status, err := handles.ListNext(h, 0)
				if status == TransferEnd {
					break
				}
				if status != TransferOK {
					t.Fatal(err)
				}
				for _, e := range entries {
					at(e.Size)
				}
			}
			_, _ = handles.CloseList(h)
		},
	} {
		few, many := held(small, list), held(large, list)
		t.Logf("%s: %d bytes held at %d entries, %d at %d", name, few, small, many, large)
		if many > few+slack {
			t.Errorf("%s: held %d bytes listing %d entries and %d listing %d", name, few, small, many, large)
		}
	}
}
