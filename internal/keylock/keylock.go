// Package keylock provides non-blocking per-key mutual exclusion.
package keylock

import "sync"

// Set holds locks keyed by string. The zero value is ready to use.
type Set struct {
	mu   sync.Mutex
	held map[string]struct{}
}

// TryLock acquires the lock for key without waiting. It returns a release function and true on
// success, or false while another holder has the key.
func (s *Set) TryLock(key string) (func(), bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, busy := s.held[key]; busy {
		return nil, false
	}

	if s.held == nil {
		s.held = make(map[string]struct{})
	}

	s.held[key] = struct{}{}

	return func() {
		s.mu.Lock()
		defer s.mu.Unlock()

		delete(s.held, key)
	}, true
}
