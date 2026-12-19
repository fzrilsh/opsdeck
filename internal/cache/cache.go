package cache

import (
	"sync"
	"time"
)

type entry struct {
	value     any
	expiresAt time.Time
}

type call struct {
	wg  sync.WaitGroup
	val any
	err error
}

// Store is a thread-safe TTL cache with in-flight request coalescing.
type Store struct {
	mu       sync.Mutex
	entries  map[string]entry
	inflight map[string]*call
}

func New() *Store {
	return &Store{
		entries:  make(map[string]entry),
		inflight: make(map[string]*call),
	}
}

func Get[T any](s *Store, key string, ttl time.Duration, forceRefresh bool, loader func() (T, error)) (T, error) {
	now := time.Now()
	s.mu.Lock()
	if !forceRefresh {
		if e, ok := s.entries[key]; ok && e.expiresAt.After(now) {
			v := e.value.(T)
			s.mu.Unlock()
			return v, nil
		}
	}
	if c, ok := s.inflight[key]; ok {
		s.mu.Unlock()
		c.wg.Wait()
		if c.err != nil {
			var zero T
			return zero, c.err
		}
		return c.val.(T), nil
	}

	c := &call{}
	c.wg.Add(1)
	s.inflight[key] = c
	s.mu.Unlock()

	val, err := loader()

	s.mu.Lock()
	delete(s.inflight, key)
	if err == nil {
		s.entries[key] = entry{
			value:     val,
			expiresAt: time.Now().Add(ttl),
		}
	}
	c.val = val
	c.err = err
	c.wg.Done()
	s.mu.Unlock()

	return val, err
}

func (s *Store) Invalidate(prefix string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for k := range s.entries {
		if len(k) >= len(prefix) && k[:len(prefix)] == prefix {
			delete(s.entries, k)
		}
	}
}
