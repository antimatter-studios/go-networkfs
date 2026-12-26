package observe

import (
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/antimatter-studios/go-networkfs/pkg/api"
)

type recorder struct {
	mu       sync.Mutex
	events   []string
	running  map[string]int
	duration time.Duration
}

func (r *recorder) OpStart(op, path string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.running == nil {
		r.running = map[string]int{}
	}
	r.running[op+path]++
	r.events = append(r.events, "start "+op+path)
}

func (r *recorder) OpEnd(op, path string, _ error, duration time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.running[op+path]--
	r.duration = duration
	r.events = append(r.events, "end "+op+path)
}

func succeed() error { return nil }

func mounted(t *testing.T) (*Slot, *recorder) {
	t.Helper()
	s, r := &Slot{}, &recorder{}
	if err := s.Mount(api.WithObserver(context.Background(), r), succeed); err != nil {
		t.Fatal(err)
	}
	return s, r
}

// wantObserved requires that an operation on s is observed by r.
func wantObserved(t *testing.T, s *Slot, r *recorder) {
	t.Helper()
	before := len(r.events)
	_ = Do(s, "stat", "/a", succeed)
	if got := r.events[before:]; !slices.Equal(got, []string{"start stat/a", "end stat/a"}) {
		t.Errorf("observed %q, want a stat", got)
	}
}

func TestAFailedRemountKeepsTheObserver(t *testing.T) {
	s, r := mounted(t)
	refused, other := errors.New("refused"), &recorder{}
	err := s.Mount(api.WithObserver(context.Background(), other), func() error { return refused })
	if err != refused {
		t.Fatalf("Mount = %v", err)
	}
	if want := []string{"start mount", "end mount"}; !slices.Equal(other.events, want) {
		t.Errorf("the refused mount's observer saw %q, want %q", other.events, want)
	}
	wantObserved(t, s, r)
}

func TestAnUnmountThatNeverRanKeepsTheObserver(t *testing.T) {
	s, r := mounted(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := s.Unmount(ctx, func() error { t.Error("the unmount ran"); return nil }); !errors.Is(err, context.Canceled) {
		t.Fatalf("Unmount = %v", err)
	}
	wantObserved(t, s, r)
}

// A mount whose caller stopped waiting is still made, and is observed.
func TestAMountMadeAfterItsCallerLeftIsObserved(t *testing.T) {
	s, r := &Slot{}, &recorder{}
	ctx, cancel := context.WithCancel(api.WithObserver(context.Background(), r))
	entered, leave := make(chan struct{}), make(chan struct{})
	go func() { <-entered; cancel() }()
	if err := s.Mount(ctx, func() error { close(entered); <-leave; return nil }); !errors.Is(err, context.Canceled) {
		t.Fatalf("Mount = %v", err)
	}
	close(leave)
	for deadline := time.Now().Add(5 * time.Second); s.current.Load() == nil; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the mount was never observed")
		}
	}
	wantObserved(t, s, r)
}

func TestAListingLeavesOutItsCallersTime(t *testing.T) {
	s, r := mounted(t)
	const callers = 50 * time.Millisecond
	start := time.Now()
	err := List(s, "/", func(api.FileInfo) error { time.Sleep(callers); return nil },
		func(yield func(api.FileInfo) error) error { return yield(api.FileInfo{}) })
	if err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(start); r.duration < 0 || r.duration > elapsed-callers {
		t.Errorf("a listing of %v, %v of them its caller's, was observed to take %v", elapsed, callers, r.duration)
	}
}

// file is a reader and a writer with a way of its own to copy.
type file struct{ strings.Reader }

func (*file) Close() error                { return nil }
func (*file) Write(p []byte) (int, error) { return len(p), nil }
func (*file) ReadFrom(io.Reader) (int64, error) {
	return 0, nil
}

func TestAnUnobservedMountReturnsTheDriversFiles(t *testing.T) {
	s, inner := &Slot{}, &file{}
	if err := s.Mount(context.Background(), succeed); err != nil {
		t.Fatal(err)
	}
	r, _ := Open(context.Background(), s, "/a", func() (io.ReadCloser, error) { return inner, nil })
	w, _ := Create(context.Background(), s, "create_file", "/a", func() (io.WriteCloser, error) { return inner, nil })
	if r != io.ReadCloser(inner) || w != io.WriteCloser(inner) {
		t.Errorf("got %T and %T, want the driver's own", r, w)
	}
}

func TestObservedFilesKeepTheirOwnCopying(t *testing.T) {
	s, r := mounted(t)
	inner := &file{}
	reader, _ := Open(context.Background(), s, "/a", func() (io.ReadCloser, error) { return inner, nil })
	writer, _ := Create(context.Background(), s, "create_file", "/a", func() (io.WriteCloser, error) { return inner, nil })
	before := len(r.events)
	if _, err := reader.(io.WriterTo).WriteTo(io.Discard); err != nil {
		t.Fatal(err)
	}
	if _, err := writer.(io.ReaderFrom).ReadFrom(strings.NewReader("a")); err != nil {
		t.Fatal(err)
	}
	want := []string{"start read/a", "end read/a", "start write/a", "end write/a"}
	if got := r.events[before:]; !slices.Equal(got, want) {
		t.Errorf("observed %q, want %q", got, want)
	}
}

// Operations race the mount's end: each start has its end, and none follows
// the end of the unmount.
func TestTheMountsEndEndsEverything(t *testing.T) {
	for range 50 {
		s, r := mounted(t)
		var calls sync.WaitGroup
		for range 8 {
			calls.Go(func() {
				for range 20 {
					_ = Do(s, "stat", "/a", succeed)
				}
			})
		}
		if err := s.Unmount(context.Background(), succeed); err != nil {
			t.Fatal(err)
		}
		calls.Wait()
		if last := r.events[len(r.events)-1]; last != "end unmount" {
			t.Fatalf("the last callback is %q, want the end of the unmount", last)
		}
		for op, running := range r.running {
			if running != 0 {
				t.Fatalf("%d of %s never ended", running, op)
			}
		}
	}
}
