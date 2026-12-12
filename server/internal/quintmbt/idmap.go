package quintmbt

import (
	"fmt"
	"sync"
)

// IDMap maintains a thread-safe bidirectional mapping between abstract Quint
// identifiers (e.g. "i1", replica 1) and concrete Go/store identifiers (e.g. "pin_...", "srp_...").
type IDMap[A comparable, C comparable] struct {
	mu      sync.RWMutex
	forward map[A]C
	reverse map[C]A
}

// NewIDMap constructs an empty bidirectional IDMap.
func NewIDMap[A comparable, C comparable]() *IDMap[A, C] {
	return &IDMap[A, C]{
		forward: make(map[A]C),
		reverse: make(map[C]A),
	}
}

// Bind associates abstract ID a with concrete ID c. It returns an error if either
// side is already bound to a different counterpart.
func (m *IDMap[A, C]) Bind(a A, c C) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if prev, ok := m.forward[a]; ok && prev != c {
		return fmt.Errorf("quintmbt: abstract ID %v already bound to %v (cannot bind %v)", a, prev, c)
	}
	if prev, ok := m.reverse[c]; ok && prev != a {
		return fmt.Errorf("quintmbt: concrete ID %v already bound to %v (cannot bind %v)", c, prev, a)
	}
	m.forward[a] = c
	m.reverse[c] = a
	return nil
}

// Concrete looks up the concrete ID for abstract ID a.
func (m *IDMap[A, C]) Concrete(a A) (C, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	c, ok := m.forward[a]
	return c, ok
}

// Abstract looks up the abstract ID for concrete ID c.
func (m *IDMap[A, C]) Abstract(c C) (A, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	a, ok := m.reverse[c]
	return a, ok
}

// Len returns the number of mapped pairs.
func (m *IDMap[A, C]) Len() int {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return len(m.forward)
}
