// SPDX-License-Identifier: Apache-2.0

package gcra

import (
	"math"
	"testing"
)

func FuzzTake(f *testing.F) {
	f.Add(int64(0), int64(1_000), int64(10), int64(5), int64(1))
	f.Add(int64(5_000), int64(1_000), int64(1), int64(1), int64(2))
	f.Add(int64(math.MaxInt64), int64(0), int64(math.MaxInt64), int64(1), int64(1))
	f.Fuzz(func(t *testing.T, tat, now, interval, burst, cost int64) {
		if now < 0 || tat < 0 || interval < 1 || burst < 1 || cost < 0 || burst > math.MaxInt64/interval {
			t.Skip()
		}
		tau := interval * burst
		newTAT, r, ok := Take(tat, now, interval, tau, cost)
		if !ok {
			if cost == 0 {
				t.Fatal("overflow reported for a peek")
			}
			return
		}
		if r.Remaining < 0 || r.RetryAfter < 0 || r.ResetAfter < 0 {
			t.Fatalf("negative field: %+v", r)
		}
		if r.Allowed {
			if r.RetryAfter != 0 {
				t.Fatalf("allowed with retry after: %+v", r)
			}
			if r.Remaining > burst-cost {
				t.Fatalf("remaining %d exceeds burst %d minus cost %d", r.Remaining, burst, cost)
			}
			if newTAT < now || newTAT < tat {
				t.Fatalf("TAT moved backwards: %d", newTAT)
			}
		} else if r.RetryAfter == 0 {
			t.Fatalf("denied without retry after: %+v", r)
		}
		if refunded := Refund(newTAT, now, interval, cost); refunded < now {
			t.Fatalf("refund moved TAT before now: %d < %d", refunded, now)
		}
	})
}
