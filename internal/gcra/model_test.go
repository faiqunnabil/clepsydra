// SPDX-License-Identifier: Apache-2.0

package gcra

import (
	"math/big"
	"math/rand/v2"
	"testing"
)

// tokenBucket is an exact continuous token bucket used as the reference
// model: tokens = min(B, tokens + elapsed / T), admit when tokens >= n.
type tokenBucket struct {
	tokens   *big.Rat
	capacity *big.Rat
	interval *big.Rat
	last     int64
}

func newTokenBucket(interval, burst, start int64) *tokenBucket {
	return &tokenBucket{
		tokens:   new(big.Rat).SetInt64(burst),
		capacity: new(big.Rat).SetInt64(burst),
		interval: new(big.Rat).SetInt64(interval),
		last:     start,
	}
}

func (tb *tokenBucket) take(now, cost int64) bool {
	refill := new(big.Rat).SetInt64(now - tb.last)
	refill.Quo(refill, tb.interval)
	tb.tokens.Add(tb.tokens, refill)
	if tb.tokens.Cmp(tb.capacity) > 0 {
		tb.tokens.Set(tb.capacity)
	}
	tb.last = now
	n := new(big.Rat).SetInt64(cost)
	if tb.tokens.Cmp(n) < 0 {
		return false
	}
	tb.tokens.Sub(tb.tokens, n)
	return true
}

func TestDifferentialAgainstTokenBucket(t *testing.T) {
	sequences := 100_000
	if testing.Short() {
		sequences = 5_000
	}
	rng := rand.New(rand.NewPCG(42, 99))
	for seq := range sequences {
		interval, burst := randomParams(rng)
		steps := randomSequence(rng, interval, burst, 25)
		b := bucket{interval: interval, tau: interval * burst}
		model := newTokenBucket(interval, burst, steps[0].now)
		for i, s := range steps {
			got := b.take(s.now, s.cost).Allowed
			if want := model.take(s.now, s.cost); got != want {
				t.Fatalf("sequence %d step %d (interval %d burst %d now %d cost %d): gcra=%v model=%v",
					seq, i, interval, burst, s.now, s.cost, got, want)
			}
		}
	}
}
