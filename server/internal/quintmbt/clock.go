package quintmbt

import (
	"sync/atomic"
	"time"
)

// FakeClock provides a concurrency-safe deterministic clock for MBT replay
// and trace validation where each logical Quint tick maps to a fixed duration
// (typically 1 second).
type FakeClock struct {
	unixNano atomic.Int64
	tickStep time.Duration
}

// NewFakeClock initializes a FakeClock starting at start with the given per-tick step.
// If tickStep <= 0, it defaults to time.Second.
func NewFakeClock(start time.Time, tickStep time.Duration) *FakeClock {
	if tickStep <= 0 {
		tickStep = time.Second
	}
	c := &FakeClock{tickStep: tickStep}
	c.unixNano.Store(start.UTC().UnixNano())
	return c
}

// Now returns the current logical time in UTC.
func (c *FakeClock) Now() time.Time {
	return time.Unix(0, c.unixNano.Load()).UTC()
}

// Advance moves the clock forward by d.
func (c *FakeClock) Advance(d time.Duration) time.Time {
	return time.Unix(0, c.unixNano.Add(int64(d))).UTC()
}

// Tick advances the clock by one logical Quint step.
func (c *FakeClock) Tick() time.Time {
	return c.Advance(c.tickStep)
}

// Set resets the clock to t.
func (c *FakeClock) Set(t time.Time) {
	c.unixNano.Store(t.UTC().UnixNano())
}
