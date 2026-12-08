// SPDX-License-Identifier: Apache-2.0

package clepsydra

import (
	"sync"
	"sync/atomic"
	"time"
)

// BreakerConfig configures the store circuit breaker.
type BreakerConfig struct {
	// ConsecutiveFailures opens the breaker. Default 5.
	ConsecutiveFailures int
	// OpenFor is how long the breaker stays open before letting one probe
	// through. Default 2s.
	OpenFor time.Duration
}

type breakerState uint32

const (
	breakerClosed breakerState = iota
	breakerHalfOpen
	breakerOpen
)

func (s breakerState) String() string {
	switch s {
	case breakerHalfOpen:
		return "half-open"
	case breakerOpen:
		return "open"
	default:
		return "closed"
	}
}

type breaker struct {
	threshold int32
	openFor   time.Duration
	onChange  func(from, to breakerState)

	state    atomic.Uint32
	failures atomic.Int32

	mu       sync.Mutex
	openedAt time.Time
	probing  bool
}

func newBreaker(cfg BreakerConfig, onChange func(from, to breakerState)) *breaker {
	if cfg.ConsecutiveFailures <= 0 {
		cfg.ConsecutiveFailures = 5
	}
	if cfg.OpenFor <= 0 {
		cfg.OpenFor = 2 * time.Second
	}
	return &breaker{
		threshold: int32(min(cfg.ConsecutiveFailures, 1<<30)), //nolint:gosec // bounded above
		openFor:   cfg.OpenFor,
		onChange:  onChange,
	}
}

// allow reports whether the store may be called.
func (b *breaker) allow() bool {
	if breakerState(b.state.Load()) == breakerClosed {
		return true
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	switch breakerState(b.state.Load()) {
	case breakerClosed:
		return true
	case breakerOpen:
		if time.Since(b.openedAt) < b.openFor {
			return false
		}
		b.transition(breakerOpen, breakerHalfOpen)
		b.probing = true
		return true
	default:
		if b.probing {
			return false
		}
		b.probing = true
		return true
	}
}

func (b *breaker) success() {
	if breakerState(b.state.Load()) == breakerClosed {
		if b.failures.Load() != 0 {
			b.failures.Store(0)
		}
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if breakerState(b.state.Load()) == breakerHalfOpen {
		b.probing = false
		b.failures.Store(0)
		b.transition(breakerHalfOpen, breakerClosed)
	}
}

func (b *breaker) failure() {
	b.mu.Lock()
	defer b.mu.Unlock()
	switch breakerState(b.state.Load()) {
	case breakerClosed:
		if b.failures.Add(1) >= b.threshold {
			b.open(breakerClosed)
		}
	case breakerHalfOpen:
		b.open(breakerHalfOpen)
	}
}

// abandon releases a half-open probe whose outcome says nothing about the
// store, such as a call canceled by its caller.
func (b *breaker) abandon() {
	if breakerState(b.state.Load()) == breakerClosed {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if breakerState(b.state.Load()) == breakerHalfOpen {
		b.probing = false
	}
}

func (b *breaker) open(from breakerState) {
	b.openedAt = time.Now()
	b.probing = false
	b.transition(from, breakerOpen)
}

func (b *breaker) transition(from, to breakerState) {
	b.state.Store(uint32(to))
	if b.onChange != nil {
		b.onChange(from, to)
	}
}
