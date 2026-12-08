// SPDX-License-Identifier: Apache-2.0

package gcra

import (
	"math"
	"math/rand/v2"
	"testing"
)

type bucket struct {
	tat, interval, tau int64
}

func (b *bucket) take(now, cost int64) Result {
	newTAT, r, ok := Take(b.tat, now, b.interval, b.tau, cost)
	if !ok {
		panic("unexpected overflow")
	}
	if r.Allowed && cost > 0 {
		b.tat = newTAT
	}
	return r
}

func TestSanityBurstThenDeny(t *testing.T) {
	const interval, burst = int64(100), int64(5)
	b := bucket{interval: interval, tau: interval * burst}
	now := int64(1_000)
	for i := int64(1); i <= burst; i++ {
		r := b.take(now, 1)
		if !r.Allowed || r.Remaining != burst-i {
			t.Fatalf("request %d: got %+v, want allowed with remaining %d", i, r, burst-i)
		}
	}
	r := b.take(now, 1)
	if r.Allowed || r.RetryAfter != interval || r.Remaining != 0 {
		t.Fatalf("request %d: got %+v, want denied with retry %d and remaining 0", burst+1, r, interval)
	}
}

func TestFreshBucket(t *testing.T) {
	_, r, ok := Take(0, 500, 10, 30, 1)
	if !ok || !r.Allowed || r.Remaining != 2 || r.ResetAfter != 10 || r.RetryAfter != 0 {
		t.Fatalf("got %+v ok=%v", r, ok)
	}
}

func TestPeekDoesNotChangeTAT(t *testing.T) {
	newTAT, r, ok := Take(1_050, 1_000, 10, 100, 0)
	if !ok || !r.Allowed || newTAT != 1_050 || r.Remaining != 5 {
		t.Fatalf("newTAT=%d r=%+v ok=%v", newTAT, r, ok)
	}
}

func TestDeniedRemainingClampsAfterQuotaShrinks(t *testing.T) {
	_, r, ok := Take(10_000, 1_000, 10, 100, 1)
	if !ok || r.Allowed || r.Remaining != 0 || r.RetryAfter != 10_000+10-100-1_000 {
		t.Fatalf("got %+v", r)
	}
}

func TestTakeOverflow(t *testing.T) {
	if _, _, ok := Take(math.MaxInt64-5, 0, 2, 10, 3); ok {
		t.Fatal("want overflow")
	}
	if _, _, ok := Take(math.MaxInt64-6, 0, 2, 10, 3); !ok {
		t.Fatal("want no overflow at the exact limit")
	}
}

func TestRefund(t *testing.T) {
	tests := []struct {
		name                     string
		tat, now, interval, cost int64
		want                     int64
	}{
		{"partial", 1_100, 1_000, 10, 3, 1_070},
		{"clamps to now", 1_100, 1_000, 10, 50, 1_000},
		{"exact to now", 1_100, 1_000, 10, 10, 1_000},
		{"stale tat", 500, 1_000, 10, 3, 1_000},
		{"zero cost", 1_100, 1_000, 10, 0, 1_100},
		{"huge cost", 1_100, 1_000, 10, math.MaxInt64, 1_000},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := Refund(tt.tat, tt.now, tt.interval, tt.cost); got != tt.want {
				t.Fatalf("Refund() = %d, want %d", got, tt.want)
			}
		})
	}
}

func TestTakeAllocs(t *testing.T) {
	var sink Result
	allocs := testing.AllocsPerRun(1000, func() {
		_, sink, _ = Take(1_000, 1_000, 10, 100, 1)
	})
	_ = sink
	if allocs != 0 {
		t.Fatalf("Take allocates %v times per call, want 0", allocs)
	}
}

type step struct {
	now, cost int64
}

func randomSequence(rng *rand.Rand, interval, burst int64, n int) []step {
	steps := make([]step, n)
	now := rng.Int64N(1_000_000)
	for i := range steps {
		switch rng.IntN(4) {
		case 0:
		case 1:
			now += rng.Int64N(interval)
		case 2:
			now += rng.Int64N(interval * (burst + 2))
		default:
			now += rng.Int64N(interval*3) + 1
		}
		steps[i] = step{now: now, cost: rng.Int64N(burst + 2)}
	}
	return steps
}

func randomParams(rng *rand.Rand) (interval, burst int64) {
	return rng.Int64N(1_000) + 1, rng.Int64N(20) + 1
}

func TestPropertyRateBound(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	for range 2_000 {
		interval, burst := randomParams(rng)
		tau := interval * burst
		b := bucket{interval: interval, tau: tau}
		steps := randomSequence(rng, interval, burst, 60)
		allowed := make([]int64, len(steps))
		for i, s := range steps {
			if b.take(s.now, s.cost).Allowed {
				allowed[i] = s.cost
			}
		}
		for i := range steps {
			var sum int64
			for j := i; j < len(steps); j++ {
				sum += allowed[j]
				if delta := steps[j].now - steps[i].now; sum*interval > tau+delta {
					t.Fatalf("I1: %d units allowed in %d with interval %d burst %d", sum, delta, interval, burst)
				}
			}
		}
	}
}

func TestPropertyNoStarvation(t *testing.T) {
	rng := rand.New(rand.NewPCG(3, 4))
	for range 5_000 {
		interval, burst := randomParams(rng)
		b := bucket{interval: interval, tau: interval * burst}
		steps := randomSequence(rng, interval, burst, 20)
		for _, s := range steps {
			b.take(s.now, s.cost)
		}
		last := steps[len(steps)-1].now
		cost := rng.Int64N(burst) + 1
		if r := b.take(last+interval*burst, cost); !r.Allowed {
			t.Fatalf("I2: cost %d denied after idling one burst window: %+v", cost, r)
		}
	}
}

func TestPropertyRetryAfterExact(t *testing.T) {
	rng := rand.New(rand.NewPCG(5, 6))
	for range 5_000 {
		interval, burst := randomParams(rng)
		b := bucket{interval: interval, tau: interval * burst}
		for _, s := range randomSequence(rng, interval, burst, 30) {
			if s.cost > burst {
				continue
			}
			snapshot := b
			r := b.take(s.now, s.cost)
			if r.Allowed {
				continue
			}
			early := snapshot
			if early.take(s.now+r.RetryAfter-1, s.cost).Allowed {
				t.Fatalf("I3: allowed 1 before RetryAfter %d", r.RetryAfter)
			}
			onTime := snapshot
			if !onTime.take(s.now+r.RetryAfter, s.cost).Allowed {
				t.Fatalf("I3: denied at RetryAfter %d", r.RetryAfter)
			}
		}
	}
}

func TestPropertyRemainingExact(t *testing.T) {
	rng := rand.New(rand.NewPCG(7, 8))
	for range 5_000 {
		interval, burst := randomParams(rng)
		b := bucket{interval: interval, tau: interval * burst}
		for _, s := range randomSequence(rng, interval, burst, 30) {
			r := b.take(s.now, s.cost)
			if !r.Allowed {
				continue
			}
			probe := b
			for k := range r.Remaining {
				if !probe.take(s.now, 1).Allowed {
					t.Fatalf("I4: unit %d of %d remaining denied", k+1, r.Remaining)
				}
			}
			if probe.take(s.now, 1).Allowed {
				t.Fatalf("I4: unit %d allowed beyond remaining %d", r.Remaining+1, r.Remaining)
			}
		}
	}
}

func TestPropertyPeekAndDenyArePure(t *testing.T) {
	rng := rand.New(rand.NewPCG(9, 10))
	for range 5_000 {
		interval, burst := randomParams(rng)
		b := bucket{interval: interval, tau: interval * burst}
		for _, s := range randomSequence(rng, interval, burst, 30) {
			before := b.tat
			r := b.take(s.now, s.cost)
			if (s.cost == 0 || !r.Allowed) && b.tat != before {
				t.Fatalf("I5/I6: state changed by cost %d allowed=%v", s.cost, r.Allowed)
			}
		}
	}
}

func TestPropertyRefundNeverOverfills(t *testing.T) {
	rng := rand.New(rand.NewPCG(11, 12))
	for range 5_000 {
		interval, burst := randomParams(rng)
		tau := interval * burst
		b := bucket{interval: interval, tau: tau}
		for _, s := range randomSequence(rng, interval, burst, 30) {
			if rng.IntN(3) == 0 {
				b.tat = Refund(b.tat, s.now, interval, s.cost)
			} else {
				b.take(s.now, s.cost)
			}
			if _, r, _ := Take(b.tat, s.now, interval, tau, 0); r.Remaining > burst {
				t.Fatalf("I7: remaining %d exceeds burst %d", r.Remaining, burst)
			}
		}
	}
}

func BenchmarkGCRA(b *testing.B) {
	tat, now := int64(0), int64(0)
	for b.Loop() {
		now += 7
		newTAT, r, _ := Take(tat, now, 10, 100, 1)
		if r.Allowed {
			tat = newTAT
		}
	}
}
