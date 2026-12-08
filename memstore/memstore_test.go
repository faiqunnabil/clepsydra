// SPDX-License-Identifier: Apache-2.0

package memstore_test

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/gopolis/clepsydra"
	"github.com/gopolis/clepsydra/clepsydratest"
	"github.com/gopolis/clepsydra/memstore"
)

var ctx = context.Background()

func TestConformance(t *testing.T) {
	clepsydratest.StoreConformance(t, func(*testing.T) clepsydra.Store { return memstore.New() })
}

func TestConformanceTinyStore(t *testing.T) {
	clepsydratest.StoreConformance(t, func(*testing.T) clepsydra.Store {
		return memstore.New(memstore.WithShards(1), memstore.WithMaxKeys(0))
	})
}

func TestRefillsOverTime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := memstore.New()
		q := clepsydra.Quota{Rate: clepsydra.PerSecond(10), Burst: 2}
		mustTake(t, s, "k", q, 2)
		if r := mustTake(t, s, "k", q, 1); r.Allowed || r.RetryAfter != 100*time.Millisecond {
			t.Fatalf("got %+v, want denied for 100ms", r)
		}
		time.Sleep(99 * time.Millisecond)
		if r := mustTake(t, s, "k", q, 1); r.Allowed {
			t.Fatalf("allowed 1ms early: %+v", r)
		}
		time.Sleep(time.Millisecond)
		if r := mustTake(t, s, "k", q, 1); !r.Allowed || r.Remaining != 0 || r.ResetAfter != 200*time.Millisecond {
			t.Fatalf("got %+v, want allowed with remaining 0 and reset 200ms", r)
		}
	})
}

func TestQuotaChangeKeepsState(t *testing.T) {
	s := memstore.New()
	fast := clepsydra.Quota{Rate: clepsydra.PerHour(4), Burst: 4}
	slow := clepsydra.Quota{Rate: clepsydra.PerHour(1), Burst: 4}
	mustTake(t, s, "k", fast, 4)
	if r := mustTake(t, s, "k", slow, 1); !r.Allowed || r.Remaining != 2 {
		t.Fatalf("got %+v, want the stored TAT reused: allowed with remaining 2", r)
	}
}

func TestMaxKeysEvictsUnderPressure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := memstore.New(memstore.WithShards(1), memstore.WithMaxKeys(4))
		q := clepsydra.Quota{Rate: clepsydra.PerHour(1), Burst: 1}
		for i := range 10 {
			mustTake(t, s, fmt.Sprint("key-", i), q, 1)
		}
		if n := s.Len(); n != 4 {
			t.Fatalf("Len() = %d, want 4", n)
		}
		if expired, pressure := s.Evictions(); expired != 0 || pressure != 6 {
			t.Fatalf("Evictions() = %d, %d, want 0, 6", expired, pressure)
		}
	})
}

func TestMaxKeysPrefersExpired(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := memstore.New(memstore.WithShards(1), memstore.WithMaxKeys(2))
		q := clepsydra.Quota{Rate: clepsydra.PerSecond(1), Burst: 1}
		mustTake(t, s, "a", q, 1)
		time.Sleep(2 * time.Second)
		mustTake(t, s, "b", q, 1)
		mustTake(t, s, "c", q, 1)
		if expired, pressure := s.Evictions(); expired != 1 || pressure != 0 {
			t.Fatalf("Evictions() = %d, %d, want 1, 0", expired, pressure)
		}
	})
}

func TestCleanupDropsExpiredEntries(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := memstore.New(memstore.WithShards(1))
		q := clepsydra.Quota{Rate: clepsydra.PerSecond(1), Burst: 1}
		for i := range 50 {
			mustTake(t, s, fmt.Sprint("old-", i), q, 1)
		}
		time.Sleep(2 * time.Second)
		for i := range 200 {
			mustTake(t, s, fmt.Sprint("new-", i), q, 1)
		}
		if expired, _ := s.Evictions(); expired == 0 {
			t.Fatal("no expired entries were cleaned up")
		}
	})
}

func TestCleanupBoundsExpiredKeys(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := memstore.New(memstore.WithShards(1), memstore.WithMaxKeys(0))
		q := clepsydra.Quota{Rate: clepsydra.PerSecond(1000), Burst: 1}
		peak := 0
		for i := range 10_000 {
			mustTake(t, s, fmt.Sprint("k-", i), q, 1)
			time.Sleep(time.Millisecond)
			peak = max(peak, s.Len())
		}
		if peak > 32 {
			t.Fatalf("Len() peaked at %d with one live key at a time, want expired keys reclaimed as fast as they arrive", peak)
		}
	})
}

func TestRefundDeletesWhenFull(t *testing.T) {
	s := memstore.New()
	q := clepsydra.Quota{Rate: clepsydra.PerHour(1), Burst: 3}
	mustTake(t, s, "k", q, 1)
	if err := s.Refund(ctx, "k", q, 1); err != nil {
		t.Fatal(err)
	}
	if n := s.Len(); n != 0 {
		t.Fatalf("Len() = %d after full refund, want 0", n)
	}
}

func TestInvalidInput(t *testing.T) {
	s := memstore.New()
	valid := clepsydra.Quota{Rate: clepsydra.PerSecond(1), Burst: 1}
	if _, err := s.Take(ctx, "k", clepsydra.Quota{}, 1); err == nil {
		t.Error("Take with invalid quota: want error")
	}
	if _, err := s.Take(ctx, "k", valid, -1); err == nil {
		t.Error("Take with negative cost: want error")
	}
	if err := s.Refund(ctx, "k", valid, -1); err == nil {
		t.Error("Refund with negative cost: want error")
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if err := s.Reset(canceled, "k"); err == nil {
		t.Error("Reset with canceled context: want error")
	}
}

func TestTATOverflow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := memstore.New()
		s.NonBlocking()
		q := clepsydra.Quota{Rate: clepsydra.Every(time.Duration(math.MaxInt64 / 2)), Burst: 2}
		time.Sleep(time.Second)
		if _, err := s.Take(ctx, "k", q, 2); !errors.Is(err, clepsydra.ErrCostExceedsBurst) {
			t.Fatalf("err = %v, want ErrCostExceedsBurst", err)
		}
	})
}

func TestEvictionSampleMixesExpiredAndLive(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := memstore.New(memstore.WithShards(1), memstore.WithMaxKeys(16))
		short := clepsydra.Quota{Rate: clepsydra.PerSecond(1), Burst: 1}
		long := clepsydra.Quota{Rate: clepsydra.PerHour(1), Burst: 1}
		for i := range 16 {
			q := long
			if i%2 == 0 {
				q = short
			}
			mustTake(t, s, fmt.Sprint("key-", i), q, 1)
		}
		time.Sleep(2 * time.Second)
		for i := range 32 {
			mustTake(t, s, fmt.Sprint("next-", i), long, 1)
		}
		expired, pressure := s.Evictions()
		if expired == 0 || pressure == 0 || s.Len() > 16 {
			t.Fatalf("expired=%d pressure=%d len=%d", expired, pressure, s.Len())
		}
	})
}

func TestShardRounding(t *testing.T) {
	for _, n := range []int{-1, 0, 1, 3, 256, 1000} {
		s := memstore.New(memstore.WithShards(n))
		mustTake(t, s, "k", clepsydra.Quota{Rate: clepsydra.PerSecond(1), Burst: 1}, 1)
		if s.Len() != 1 {
			t.Fatalf("shards=%d: Len() = %d, want 1", n, s.Len())
		}
	}
}

func TestTakeExistingKeyAllocs(t *testing.T) {
	s := memstore.New()
	q := clepsydra.Quota{Rate: clepsydra.PerSecond(1_000_000), Burst: 1_000}
	mustTake(t, s, "existing", q, 1)
	allocs := testing.AllocsPerRun(1000, func() {
		_, _ = s.Take(ctx, "existing", q, 1)
	})
	if allocs != 0 {
		t.Fatalf("Take on an existing key allocates %v times, want 0", allocs)
	}
}

func mustTake(t *testing.T, s *memstore.Store, key string, q clepsydra.Quota, cost int64) clepsydra.Result {
	t.Helper()
	r, err := s.Take(ctx, key, q, cost)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func BenchmarkMemstoreTake(b *testing.B) {
	q := clepsydra.Quota{Rate: clepsydra.PerSecond(1_000_000), Burst: 1_000}
	b.Run("existing", func(b *testing.B) {
		s := memstore.New()
		mustTakeB(b, s, "existing", q)
		b.ReportAllocs()
		for b.Loop() {
			_, _ = s.Take(ctx, "existing", q, 1)
		}
	})
}

func BenchmarkMemstoreTakeParallel(b *testing.B) {
	// A slow rate with a huge burst keeps every key live and allowed, so the
	// benchmark measures updates of existing keys, not re-insertion.
	q := clepsydra.Quota{Rate: clepsydra.PerSecond(100), Burst: 1 << 30}
	s := memstore.New()
	keys := make([]string, 10_000)
	for i := range keys {
		keys[i] = fmt.Sprint("key-", i)
		mustTakeB(b, s, keys[i], q)
	}
	var seed atomic.Int64
	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		i := int(seed.Add(7919))
		for pb.Next() {
			_, _ = s.Take(ctx, keys[i%len(keys)], q, 1)
			i += 7
		}
	})
}

func mustTakeB(b *testing.B, s *memstore.Store, key string, q clepsydra.Quota) {
	b.Helper()
	if _, err := s.Take(ctx, key, q, 1); err != nil {
		b.Fatal(err)
	}
}
