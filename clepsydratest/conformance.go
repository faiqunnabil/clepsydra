// SPDX-License-Identifier: Apache-2.0

package clepsydratest

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	"github.com/faiqunnabil/clepsydra"
)

// retryTolerance absorbs clock granularity for stores that use a wall or
// server clock, on top of the time measured between calls.
const retryTolerance = time.Millisecond

// StoreConformance runs the clepsydra.Store contract against stores built
// by factory. Optional contract items are skipped when the store does not
// implement clepsydra.Refunder or clepsydra.Resetter.
//
// Each subtest uses fresh random keys, so factory may return a store that
// shares state with other tests, such as a Redis database.
func StoreConformance(t *testing.T, factory func(t *testing.T) clepsydra.Store) {
	t.Helper()
	slow := clepsydra.Quota{Rate: clepsydra.PerHour(1), Burst: 5}
	interval := slow.EmissionInterval()

	t.Run("FreshBucket", func(t *testing.T) {
		s, key := factory(t), newKey()
		r := take(t, s, key, slow, 1)
		if !r.Allowed || r.Remaining != slow.Burst-1 {
			t.Fatalf("first request: got %+v, want allowed with remaining %d", r, slow.Burst-1)
		}
	})

	t.Run("BurstThenDeny", func(t *testing.T) {
		s, key := factory(t), newKey()
		start := time.Now()
		for i := int64(1); i <= slow.Burst; i++ {
			if r := take(t, s, key, slow, 1); !r.Allowed || r.Remaining != slow.Burst-i {
				t.Fatalf("request %d: got %+v, want allowed with remaining %d", i, r, slow.Burst-i)
			}
		}
		r := take(t, s, key, slow, 1)
		if r.Allowed || r.Remaining != 0 {
			t.Fatalf("request over burst: got %+v, want denied with remaining 0", r)
		}
		if lower := interval - time.Since(start) - retryTolerance; r.RetryAfter > interval || r.RetryAfter < lower {
			t.Fatalf("RetryAfter = %v, want between %v and %v", r.RetryAfter, lower, interval)
		}
	})

	t.Run("DenialKeepsState", func(t *testing.T) {
		s, key := factory(t), newKey()
		take(t, s, key, slow, slow.Burst)
		first := take(t, s, key, slow, 1)
		second := take(t, s, key, slow, 1)
		if first.Allowed || second.Allowed {
			t.Fatalf("want both denied, got %+v and %+v", first, second)
		}
		if second.RetryAfter > first.RetryAfter {
			t.Fatalf("RetryAfter grew from %v to %v after a denial", first.RetryAfter, second.RetryAfter)
		}
	})

	t.Run("PeekKeepsState", func(t *testing.T) {
		s, key := factory(t), newKey()
		take(t, s, key, slow, 2)
		for range 3 {
			if r := take(t, s, key, slow, 0); !r.Allowed || r.Remaining != slow.Burst-2 {
				t.Fatalf("peek: got %+v, want allowed with remaining %d", r, slow.Burst-2)
			}
		}
		if r := take(t, s, key, slow, 1); !r.Allowed || r.Remaining != slow.Burst-3 {
			t.Fatalf("after peeks: got %+v, want remaining %d", r, slow.Burst-3)
		}
	})

	t.Run("PeekOnFreshKey", func(t *testing.T) {
		s, key := factory(t), newKey()
		if r := take(t, s, key, slow, 0); !r.Allowed || r.Remaining != slow.Burst {
			t.Fatalf("peek: got %+v, want allowed with remaining %d", r, slow.Burst)
		}
	})

	t.Run("RefundNeverOverfills", func(t *testing.T) {
		s, key := factory(t), newKey()
		rf, ok := s.(clepsydra.Refunder)
		if !ok {
			t.Skip("store does not implement Refunder")
		}
		take(t, s, key, slow, 2)
		if err := rf.Refund(context.Background(), key, slow, 1); err != nil {
			t.Fatalf("Refund: %v", err)
		}
		if r := take(t, s, key, slow, 0); r.Remaining != slow.Burst-1 {
			t.Fatalf("after refund of 1: remaining %d, want %d", r.Remaining, slow.Burst-1)
		}
		if err := rf.Refund(context.Background(), key, slow, 100); err != nil {
			t.Fatalf("Refund: %v", err)
		}
		if r := take(t, s, key, slow, 0); r.Remaining != slow.Burst {
			t.Fatalf("after large refund: remaining %d, want %d", r.Remaining, slow.Burst)
		}
		if err := rf.Refund(context.Background(), newKey(), slow, 1); err != nil {
			t.Fatalf("Refund of unknown key: %v", err)
		}
	})

	t.Run("ResetRestoresBucket", func(t *testing.T) {
		s, key := factory(t), newKey()
		rs, ok := s.(clepsydra.Resetter)
		if !ok {
			t.Skip("store does not implement Resetter")
		}
		take(t, s, key, slow, slow.Burst)
		if err := rs.Reset(context.Background(), key); err != nil {
			t.Fatalf("Reset: %v", err)
		}
		if r := take(t, s, key, slow, 1); !r.Allowed || r.Remaining != slow.Burst-1 {
			t.Fatalf("after reset: got %+v, want full bucket", r)
		}
	})

	t.Run("KeysAreIndependent", func(t *testing.T) {
		s, a, b := factory(t), newKey(), newKey()
		take(t, s, a, slow, slow.Burst)
		if r := take(t, s, b, slow, 1); !r.Allowed || r.Remaining != slow.Burst-1 {
			t.Fatalf("other key: got %+v, want full bucket", r)
		}
	})

	t.Run("ConcurrentTakesAdmitExactlyBurst", func(t *testing.T) {
		s, key := factory(t), newKey()
		q := clepsydra.Quota{Rate: clepsydra.PerHour(1), Burst: 37}
		workers, perWorker := 100, 1000
		if testing.Short() {
			perWorker = 50
		}
		var allowed atomic.Int64
		var failed atomic.Value
		var wg sync.WaitGroup
		for range workers {
			wg.Go(func() {
				for range perWorker {
					r, err := s.Take(context.Background(), key, q, 1)
					if err != nil {
						failed.Store(err)
						return
					}
					if r.Allowed {
						allowed.Add(1)
					}
				}
			})
		}
		wg.Wait()
		if err, _ := failed.Load().(error); err != nil {
			t.Fatalf("Take: %v", err)
		}
		if got := allowed.Load(); got != q.Burst {
			t.Fatalf("allowed %d requests, want exactly %d", got, q.Burst)
		}
	})

	t.Run("CanceledContext", func(t *testing.T) {
		s := factory(t)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err := s.Take(ctx, newKey(), slow, 1)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Take with canceled context: err = %v, want context.Canceled", err)
		}
	})

	t.Run("EmptyAndLargeKeys", func(t *testing.T) {
		s := factory(t)
		take(t, s, "", slow, 0)
		if r := take(t, s, newKey()+strings.Repeat("k", 4096), slow, 1); !r.Allowed {
			t.Fatalf("4 KB key: got %+v, want allowed", r)
		}
	})

	t.Run("KeyNotRetained", func(t *testing.T) {
		s := factory(t)
		original := newKey()
		buf := []byte(original)
		view := unsafe.String(unsafe.SliceData(buf), len(buf)) //nolint:gosec // deliberately aliases buf to detect retained keys
		take(t, s, view, slow, slow.Burst)
		for i := range buf {
			buf[i] = 'x'
		}
		if r := take(t, s, original, slow, 1); r.Allowed {
			t.Fatal("state was lost after the caller reused the key buffer; stores must copy keys they keep")
		}
	})

	t.Run("KeyNotRetainedOnUpdate", func(t *testing.T) {
		s := factory(t)
		original := newKey()
		take(t, s, original, slow, 1)
		buf := []byte(original)
		view := unsafe.String(unsafe.SliceData(buf), len(buf)) //nolint:gosec // deliberately aliases buf to detect retained keys
		take(t, s, view, slow, slow.Burst-1)
		if rf, ok := s.(clepsydra.Refunder); ok {
			if err := rf.Refund(context.Background(), view, slow, 1); err != nil {
				t.Fatal(err)
			}
			take(t, s, view, slow, 1)
		}
		for i := range buf {
			buf[i] = 'x'
		}
		if r := take(t, s, original, slow, 1); r.Allowed {
			t.Fatal("state was lost after updating an existing key through a reused buffer; assigning to an existing map key replaces the stored string, so stores must not do that with the caller's key")
		}
	})
}

func take(t *testing.T, s clepsydra.Store, key string, q clepsydra.Quota, cost int64) clepsydra.Result {
	t.Helper()
	r, err := s.Take(context.Background(), key, q, cost)
	if err != nil {
		t.Fatalf("Take(cost %d): %v", cost, err)
	}
	return r
}

func newKey() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return "conformance:" + hex.EncodeToString(b)
}
