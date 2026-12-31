package memkv

import (
	"sync"
	"time"
)

type item struct {
	value     any
	expiresAt time.Time
	version   uint64
}

type InMemoryStore struct {
	data              map[string]item
	defaultExpiration time.Duration
	mu                sync.RWMutex
	stopJanitor       chan struct{}
	nextVersion       uint64
}

var Store *InMemoryStore

func init() {
	Store = NewStore(10 * time.Minute)
}

func NewStore(defaultExpiration time.Duration) *InMemoryStore {
	s := &InMemoryStore{
		data:              make(map[string]item),
		defaultExpiration: defaultExpiration,
		stopJanitor:       make(chan struct{}),
	}

	go s.janitor(1 * time.Minute)

	return s
}

// Set assigns a new store-wide version even when the value is unchanged.
func (s *InMemoryStore) Set(key string, value any, expiration ...time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()

	exp := s.defaultExpiration
	if len(expiration) > 0 {
		exp = expiration[0]
	}

	var expiresAt time.Time
	if exp > 0 {
		expiresAt = time.Now().Add(exp)
	}

	s.setLocked(key, value, expiresAt)
}

// Update atomically replaces a live value and its absolute expiry, assigning a new
// version. The callback must not block or call back into this store.
func (s *InMemoryStore) Update(key string, update func(any, bool) (any, time.Time)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	previous, found := s.data[key]
	if found && !previous.expiresAt.IsZero() && !time.Now().Before(previous.expiresAt) {
		found = false
	}
	var value any
	if found {
		value = previous.value
	}
	next, expiresAt := update(value, found)
	s.setLocked(key, next, expiresAt)
}

// SetUnless stores value unless keep accepts the live entry, which then stays
// untouched: same value, deadline and version (ISSUE-393). It returns the version of the
// entry now stored, kept or written, and reports a write (#102).
func (s *InMemoryStore) SetUnless(key string, keep func(any) bool, value any, expiresAt time.Time) (uint64, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	previous, found := s.data[key]
	if found && (previous.expiresAt.IsZero() || time.Now().Before(previous.expiresAt)) && keep(previous.value) {
		return previous.version, false
	}
	s.setLocked(key, value, expiresAt)
	return s.nextVersion, true
}

// ReplaceVersion stores value only over the observed entry while it is still live: a later
// replacement, a removed entry or an expired one stays as it is (#102). It reports a write.
func (s *InMemoryStore) ReplaceVersion(key string, version uint64, value any, expiresAt time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	it, ok := s.data[key]
	if !ok || version == 0 || it.version != version || (!it.expiresAt.IsZero() && !time.Now().Before(it.expiresAt)) {
		return false
	}
	s.setLocked(key, value, expiresAt)
	return true
}

// setLocked gives every write a distinct version while the caller holds mu.
func (s *InMemoryStore) setLocked(key string, value any, expiresAt time.Time) {
	s.nextVersion++
	if s.nextVersion == 0 {
		panic("memkv version exhausted")
	}
	s.data[key] = item{value: value, expiresAt: expiresAt, version: s.nextVersion}
}

// Get reads a live value and expires old entries atomically.
func (s *InMemoryStore) Get(key string) (any, bool) {
	value, _, ok := s.GetVersioned(key)
	return value, ok
}

// GetVersioned identifies the exact observed entry for conditional deletion.
func (s *InMemoryStore) GetVersioned(key string) (any, uint64, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	it, found := s.data[key]

	if !found {
		return nil, 0, false
	}

	if !it.expiresAt.IsZero() && !time.Now().Before(it.expiresAt) {
		delete(s.data, key)
		return nil, 0, false
	}

	return it.value, it.version, true
}

// GetExpiring reads a live value together with its absolute expiry.
func (s *InMemoryStore) GetExpiring(key string) (any, time.Time, bool) {
	value, _, expiresAt, ok := s.GetExpiringVersioned(key)
	return value, expiresAt, ok
}

// GetExpiringVersioned reads one immutable value, revision and expiry under the same lock.
func (s *InMemoryStore) GetExpiringVersioned(key string) (any, uint64, time.Time, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	it, found := s.data[key]
	if !found || (!it.expiresAt.IsZero() && !time.Now().Before(it.expiresAt)) {
		return nil, 0, time.Time{}, false
	}
	return it.value, it.version, it.expiresAt, true
}

// DeleteVersion removes only the observed entry, never a later replacement.
func (s *InMemoryStore) DeleteVersion(key string, version uint64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if it, ok := s.data[key]; !ok || version == 0 || it.version != version {
		return false
	}
	delete(s.data, key)
	return true
}

func (s *InMemoryStore) Delete(key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.data, key)
}

func (s *InMemoryStore) janitor(interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-ticker.C:
			s.cleanup()
		case <-s.stopJanitor:
			return
		}
	}
}

// cleanup removes entries at or after their absolute expiration.
func (s *InMemoryStore) cleanup() {
	now := time.Now()

	s.mu.Lock()
	defer s.mu.Unlock()

	for k, it := range s.data {
		if !it.expiresAt.IsZero() && !now.Before(it.expiresAt) {
			delete(s.data, k)
		}
	}
}

func (s *InMemoryStore) Close() {
	close(s.stopJanitor)
}
