// Package mountslot keeps a retired mount alive while its operations finish.
package mountslot

import (
	"sync"

	"github.com/antimatter-studios/go-networkfs/pkg/api"
)

type Slot[T any] struct {
	mu      sync.Mutex
	current *mount[T]
	stats   *api.MountStats
}

type mount[T any] struct {
	value     T
	users     int
	close     func() error
	closeIdle func()
}

func (s *Slot[T]) Stats() *api.MountStats {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stats
}

// Acquire pins the current mount. A non-nil release must be called once,
// after the operation finishes or the returned file handle is closed.
func (s *Slot[T]) Acquire() (T, func()) {
	s.mu.Lock()
	m := s.current
	if m == nil {
		s.mu.Unlock()
		var zero T
		return zero, nil
	}
	m.users++
	s.mu.Unlock()
	return m.value, func() {
		s.mu.Lock()
		m.users--
		retired := s.current != m
		last := m.users == 0
		s.mu.Unlock()
		if retired {
			if m.closeIdle != nil {
				m.closeIdle()
			}
			if last && m.close != nil {
				_ = m.close()
			}
		}
	}
}

// Replace publishes a fully established mount. close tears down the old
// mount after its last user. For pooled transports, closeIdle also runs at
// retirement and as each remaining user finishes.
func (s *Slot[T]) Replace(value T, stats *api.MountStats, close func() error, closeIdle func()) {
	_ = s.swap(&mount[T]{value: value, close: close, closeIdle: closeIdle}, stats)
}

func (s *Slot[T]) Clear() error { return s.swap(nil, nil) }

func (s *Slot[T]) swap(next *mount[T], stats *api.MountStats) error {
	s.mu.Lock()
	old := s.current
	s.current = next
	if next != nil {
		s.stats = stats
	}
	idle := old != nil && old.users == 0
	s.mu.Unlock()
	if old != nil && old.closeIdle != nil {
		old.closeIdle()
	}
	if idle && old.close != nil {
		return old.close()
	}
	return nil
}
