// SPDX-License-Identifier: Apache-2.0

package clepsydra

import (
	"testing"
	"testing/synctest"
	"time"
)

func TestBreakerHalfOpenAllowsOneProbe(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBreaker(BreakerConfig{}, nil)
		for range 5 {
			b.failure()
		}
		if b.allow() {
			t.Fatal("open breaker allowed a call")
		}
		time.Sleep(2 * time.Second)
		if !b.allow() {
			t.Fatal("first probe refused")
		}
		if b.allow() {
			t.Fatal("second concurrent probe allowed")
		}
		b.abandon()
		if !b.allow() {
			t.Fatal("probe refused after the previous one was abandoned")
		}
		b.success()
		if !b.allow() || breakerState(b.state.Load()) != breakerClosed {
			t.Fatal("breaker did not close after a successful probe")
		}
		b.abandon()
		b.failure()
		if breakerState(b.state.Load()) != breakerClosed {
			t.Fatal("one failure opened a fresh breaker")
		}
	})
}

func TestBreakerStateNames(t *testing.T) {
	for s, want := range map[breakerState]string{breakerClosed: "closed", breakerHalfOpen: "half-open", breakerOpen: "open"} {
		if s.String() != want {
			t.Errorf("%d.String() = %q, want %q", s, s.String(), want)
		}
	}
}
