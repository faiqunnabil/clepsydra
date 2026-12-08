// SPDX-License-Identifier: Apache-2.0

package clepsydra_test

import (
	"testing"
	"time"

	"github.com/gopolis/clepsydra"
)

func TestFixed(t *testing.T) {
	l := clepsydra.Fixed(7)
	if l.InitialLimit() != 7 || l.Update(clepsydra.Window{Limit: 7, Dropped: 100}) != 7 {
		t.Fatal("Fixed must never change")
	}
}

func TestAIMDValidation(t *testing.T) {
	for _, cfg := range []clepsydra.AIMDConfig{
		{Min: -1},
		{Min: 20, Max: 10},
		{Initial: 5, Min: 10},
		{Initial: 600},
		{Backoff: 1},
		{Backoff: -0.5},
		{Timeout: -time.Second},
	} {
		if _, err := clepsydra.AIMD(cfg); err == nil {
			t.Errorf("%+v: want error", cfg)
		}
	}
}

func TestAIMDUpdate(t *testing.T) {
	l, err := clepsydra.AIMD(clepsydra.AIMDConfig{Timeout: 100 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	if l.InitialLimit() != 20 {
		t.Fatalf("initial %d, want 20", l.InitialLimit())
	}
	tests := []struct {
		name string
		w    clepsydra.Window
		want int
	}{
		{"drops back off", clepsydra.Window{Limit: 100, Dropped: 1}, 90},
		{"slow window backs off", clepsydra.Window{Limit: 100, Samples: 5, AvgRTT: time.Second}, 90},
		{"backoff stops at min", clepsydra.Window{Limit: 10, Dropped: 1}, 10},
		{"busy window grows", clepsydra.Window{Limit: 100, MaxInFlight: 95, Samples: 5, AvgRTT: time.Millisecond}, 101},
		{"growth stops at max", clepsydra.Window{Limit: 500, MaxInFlight: 500}, 500},
		{"idle window holds", clepsydra.Window{Limit: 100, MaxInFlight: 10}, 100},
		{"out of range limit is clamped", clepsydra.Window{Limit: 1}, 10},
	}
	for _, tt := range tests {
		if got := l.Update(tt.w); got != tt.want {
			t.Errorf("%s: got %d, want %d", tt.name, got, tt.want)
		}
	}
}

func TestGradient2Validation(t *testing.T) {
	for _, cfg := range []clepsydra.Gradient2Config{
		{Min: 20, Max: 10},
		{Initial: 600},
		{Tolerance: 0.5},
		{Smoothing: 1.5},
		{Smoothing: -1},
		{LongWindow: -1},
		{QueueSize: -1},
	} {
		if _, err := clepsydra.Gradient2(cfg); err == nil {
			t.Errorf("%+v: want error", cfg)
		}
	}
}

func newGradient2(t *testing.T, cfg clepsydra.Gradient2Config) clepsydra.Limit {
	t.Helper()
	l, err := clepsydra.Gradient2(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func TestGradient2NoSamples(t *testing.T) {
	l := newGradient2(t, clepsydra.Gradient2Config{})
	if l.InitialLimit() != 20 {
		t.Fatalf("initial %d, want 20", l.InitialLimit())
	}
	if got := l.Update(clepsydra.Window{Limit: 100}); got != 100 {
		t.Errorf("empty window: got %d, want 100", got)
	}
	if got := l.Update(clepsydra.Window{Limit: 100, Dropped: 3}); got != 90 {
		t.Errorf("drops only: got %d, want 90", got)
	}
}

func TestGradient2GrowsAtSteadyLatency(t *testing.T) {
	l := newGradient2(t, clepsydra.Gradient2Config{})
	limit := 20
	for range 50 {
		limit = l.Update(clepsydra.Window{Limit: limit, Samples: 100, AvgRTT: 10 * time.Millisecond, MaxInFlight: limit})
	}
	if limit <= 20 {
		t.Fatalf("limit %d did not grow at steady latency", limit)
	}
}

func TestGradient2ShrinksWhenQueueing(t *testing.T) {
	l := newGradient2(t, clepsydra.Gradient2Config{Initial: 200, Tolerance: 1})
	limit := 200
	for range 20 {
		limit = l.Update(clepsydra.Window{Limit: limit, Samples: 100, AvgRTT: 10 * time.Millisecond, MaxInFlight: limit})
	}
	before := limit
	for range 40 {
		limit = l.Update(clepsydra.Window{Limit: limit, Samples: 100, AvgRTT: kneeRTT(limit, 50, 10*time.Millisecond), MaxInFlight: limit})
	}
	if limit > 50*3/2 {
		t.Fatalf("limit went from %d to %d with a queue forming above 50, want it near 50", before, limit)
	}
}

func TestGradient2HoldsWhenUnderused(t *testing.T) {
	l := newGradient2(t, clepsydra.Gradient2Config{})
	if got := l.Update(clepsydra.Window{Limit: 100, Samples: 10, AvgRTT: time.Millisecond, MaxInFlight: 10}); got != 100 {
		t.Fatalf("got %d, want 100 while under half the limit is used", got)
	}
}

func TestGradient2DecaysStaleBaseline(t *testing.T) {
	l := newGradient2(t, clepsydra.Gradient2Config{LongWindow: 1})
	limit := 100
	for range 15 {
		limit = l.Update(clepsydra.Window{Limit: limit, Samples: 10, AvgRTT: time.Second, MaxInFlight: limit})
	}
	for range 30 {
		limit = l.Update(clepsydra.Window{Limit: limit, Samples: 10, AvgRTT: time.Millisecond, MaxInFlight: limit})
	}
	if limit < 100 {
		t.Fatalf("limit %d shrank after latency dropped", limit)
	}
}

// kneeRTT models a server with knee workers: the RTT stays at base while
// the limit is below the knee and grows in proportion above it, as a queue
// forms.
func kneeRTT(limit, knee int, base time.Duration) time.Duration {
	return time.Duration(float64(base) * max(1, float64(limit)/float64(knee)))
}

func TestGradient2RidesOutSlowerService(t *testing.T) {
	const knee = 30
	newRun := func() func(base time.Duration) int {
		l := newGradient2(t, clepsydra.Gradient2Config{})
		limit := 20
		return func(base time.Duration) int {
			limit = l.Update(clepsydra.Window{Limit: limit, Samples: 1000, AvgRTT: kneeRTT(limit, knee, base), MaxInFlight: limit})
			return limit
		}
	}
	step, control := newRun(), newRun()
	var limit, steady int
	for range 100 {
		limit, steady = step(10*time.Millisecond), control(10*time.Millisecond)
	}
	lowest := limit
	for range 60 {
		limit, steady = step(30*time.Millisecond), control(10*time.Millisecond)
		lowest = min(lowest, limit)
	}
	slowed := limit
	for range 40 {
		limit, steady = step(10*time.Millisecond), control(10*time.Millisecond)
	}
	t.Logf("lowest %d, slowed %d, recovered %d, never slowed %d", lowest, slowed, limit, steady)
	if lowest < knee*3/4 || slowed < knee || slowed > 2*knee {
		t.Errorf("with a 3x slower service the limit fell to %d and ended at %d, want it to stay near the knee of %d", lowest, slowed, knee)
	}
	if limit < steady*85/100 || limit > steady*115/100 {
		t.Errorf("limit %d after recovery, want within 15%% of %d, the limit without a slowdown", limit, steady)
	}
}
