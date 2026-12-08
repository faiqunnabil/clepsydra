// SPDX-License-Identifier: Apache-2.0

package clepsydra_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/faiqunnabil/clepsydra"
	"github.com/faiqunnabil/clepsydra/clepsydratest"
	"github.com/faiqunnabil/clepsydra/memstore"
)

var (
	ctx      = context.Background()
	errStore = errors.New("store down")
	quota    = clepsydra.Quota{Rate: clepsydra.PerSecond(10), Burst: 3}
)

func newLimiter(t *testing.T, s clepsydra.Store, opts ...clepsydra.LimiterOption) *clepsydra.Limiter {
	t.Helper()
	l, err := clepsydra.NewLimiter("api", s, quota, opts...)
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func TestNewLimiterValidation(t *testing.T) {
	s := memstore.New()
	tests := []struct {
		name  string
		lname string
		store clepsydra.Store
		q     clepsydra.Quota
		opts  []clepsydra.LimiterOption
	}{
		{"empty name", "", s, quota, nil},
		{"nil store", "api", nil, quota, nil},
		{"invalid quota", "api", s, clepsydra.Quota{}, nil},
		{"negative timeout", "api", s, quota, []clepsydra.LimiterOption{clepsydra.WithStoreTimeout(-1)}},
		{"negative deny cache", "api", s, quota, []clepsydra.LimiterOption{clepsydra.WithDenyCache(-1)}},
		{"local without fallback", "api", s, quota, []clepsydra.LimiterOption{clepsydra.WithFailPolicy(clepsydra.FailLocal(nil, 0.5))}},
		{"local scale zero", "api", s, quota, []clepsydra.LimiterOption{clepsydra.WithFailPolicy(clepsydra.FailLocal(s, 0))}},
		{"local scale above one", "api", s, quota, []clepsydra.LimiterOption{clepsydra.WithFailPolicy(clepsydra.FailLocal(s, 1.5))}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := clepsydra.NewLimiter(tt.lname, tt.store, tt.q, tt.opts...); err == nil {
				t.Fatal("want error")
			}
		})
	}
}

func TestLimiterAllowAndDeny(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := newLimiter(t, memstore.New())
		for i := int64(1); i <= quota.Burst; i++ {
			d, err := l.Allow(ctx, "k")
			if err != nil || !d.OK() || d.Remaining != quota.Burst-i {
				t.Fatalf("request %d: %+v, %v", i, d, err)
			}
		}
		d, err := l.Allow(ctx, "k")
		if err != nil || d.OK() || d.Outcome != clepsydra.OutcomeRateLimited {
			t.Fatalf("over burst: %+v, %v", d, err)
		}
		want := clepsydra.Decision{
			Outcome:    clepsydra.OutcomeRateLimited,
			Rule:       "api",
			Limit:      3,
			Window:     300 * time.Millisecond,
			RetryAfter: 100 * time.Millisecond,
			ResetAfter: 300 * time.Millisecond,
			NextUnit:   100 * time.Millisecond,
		}
		if d != want {
			t.Fatalf("got %+v\nwant %+v", d, want)
		}
	})
}

func TestLimiterNextUnit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := newLimiter(t, memstore.New())
		d, _ := l.Allow(ctx, "k")
		if d.NextUnit != 100*time.Millisecond || d.ResetAfter != 100*time.Millisecond {
			t.Fatalf("after 1 of 3: %+v", d)
		}
		time.Sleep(40 * time.Millisecond)
		if d, _ = l.Peek(ctx, "k"); d.NextUnit != 60*time.Millisecond || d.Remaining != 2 {
			t.Fatalf("peek 40ms later: %+v", d)
		}
		time.Sleep(time.Second)
		if d, _ = l.Peek(ctx, "k"); d.NextUnit != 100*time.Millisecond || d.Remaining != 3 {
			t.Fatalf("full bucket: %+v", d)
		}
	})
}

func TestLimiterAllowNAndQuotaOverrides(t *testing.T) {
	l := newLimiter(t, memstore.New())
	d, err := l.AllowN(ctx, "k", 3)
	if err != nil || !d.OK() || d.Remaining != 0 {
		t.Fatalf("AllowN(3): %+v, %v", d, err)
	}
	pro := clepsydra.Quota{Rate: clepsydra.PerSecond(100), Burst: 50}
	if d, err = l.AllowQuota(ctx, "tenant", pro, 10); err != nil || !d.OK() || d.Limit != 50 || d.Remaining != 40 {
		t.Fatalf("AllowQuota: %+v, %v", d, err)
	}
	if d, err = l.AllowN(ctx, "big", 4); !errors.Is(err, clepsydra.ErrCostExceedsBurst) || d.OK() || d.RetryAfter != 0 {
		t.Fatalf("cost over burst: %+v, %v", d, err)
	}
	if d, err = l.AllowN(ctx, "neg", -1); !errors.Is(err, clepsydra.ErrInvalidQuota) || d.OK() {
		t.Fatalf("negative cost: %+v, %v", d, err)
	}
	if d, err = l.AllowQuota(ctx, "bad", clepsydra.Quota{}, 1); !errors.Is(err, clepsydra.ErrInvalidQuota) || d.OK() {
		t.Fatalf("invalid quota: %+v, %v", d, err)
	}
}

func TestLimiterSetQuota(t *testing.T) {
	l := newLimiter(t, memstore.New())
	if err := l.SetQuota(clepsydra.Quota{}); !errors.Is(err, clepsydra.ErrInvalidQuota) {
		t.Fatalf("SetQuota(invalid) = %v", err)
	}
	next := clepsydra.Quota{Rate: clepsydra.PerMinute(5), Burst: 7}
	if err := l.SetQuota(next); err != nil {
		t.Fatal(err)
	}
	if l.Quota() != next || l.Name() != "api" {
		t.Fatalf("Quota() = %+v, Name() = %q", l.Quota(), l.Name())
	}
	if d, _ := l.Allow(ctx, "k"); d.Limit != 7 || d.Remaining != 6 {
		t.Fatalf("decision after SetQuota: %+v", d)
	}
}

func TestLimiterConcurrentSetQuota(t *testing.T) {
	l := newLimiter(t, memstore.New())
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			for j := range 200 {
				if i%2 == 0 {
					_ = l.SetQuota(clepsydra.Quota{Rate: clepsydra.PerSecond(int64(j + 1)), Burst: 3})
				} else {
					_, _ = l.Allow(ctx, "k")
				}
			}
		})
	}
	wg.Wait()
}

func TestLimiterReset(t *testing.T) {
	l := newLimiter(t, memstore.New(), clepsydra.WithDenyCache(10))
	_, _ = l.AllowN(ctx, "k", 3)
	if d, _ := l.Allow(ctx, "k"); d.OK() {
		t.Fatal("want denied before reset")
	}
	if err := l.Reset(ctx, "k"); err != nil {
		t.Fatal(err)
	}
	if d, _ := l.Allow(ctx, "k"); !d.OK() || d.Remaining != 2 {
		t.Fatalf("after reset: %+v", d)
	}
}

type takeOnly struct{ clepsydra.Store }

func TestLimiterResetNotSupported(t *testing.T) {
	l := newLimiter(t, takeOnly{memstore.New()})
	if err := l.Reset(ctx, "k"); !errors.Is(err, clepsydra.ErrNotSupported) {
		t.Fatalf("Reset = %v, want ErrNotSupported", err)
	}
}

func TestFailOpen(t *testing.T) {
	fs := clepsydratest.NewFaultStore(memstore.New())
	l := newLimiter(t, fs)
	fs.FailNext(1, errStore)
	d, err := l.Allow(ctx, "k")
	if !errors.Is(err, errStore) || !d.OK() || !d.Degraded || d.Remaining != 2 {
		t.Fatalf("fail open: %+v, %v", d, err)
	}
	if d, err = l.Allow(ctx, "k"); err != nil || d.Degraded {
		t.Fatalf("after recovery: %+v, %v", d, err)
	}
}

func TestFailClosed(t *testing.T) {
	fs := clepsydratest.NewFaultStore(memstore.New())
	l := newLimiter(t, fs, clepsydra.WithFailPolicy(clepsydra.FailClosed()))
	fs.FailNext(1, errStore)
	d, err := l.Allow(ctx, "k")
	if !errors.Is(err, errStore) || d.OK() || d.Outcome != clepsydra.OutcomeStoreUnavailable || !d.Degraded || d.RetryAfter != time.Second {
		t.Fatalf("fail closed: %+v, %v", d, err)
	}
}

func TestFailLocal(t *testing.T) {
	fs := clepsydratest.NewFaultStore(memstore.New())
	local := memstore.New()
	l := newLimiter(t, fs, clepsydra.WithFailPolicy(clepsydra.FailLocal(local, 0.5)))
	fs.FailNext(10, errStore)
	allowed := 0
	for range 4 {
		d, err := l.Allow(ctx, "k")
		if !errors.Is(err, errStore) || !d.Degraded {
			t.Fatalf("fail local: %+v, %v", d, err)
		}
		if d.OK() {
			allowed++
		}
	}
	if allowed != 2 {
		t.Fatalf("fallback admitted %d requests, want ceil(3 × 0.5) = 2", allowed)
	}
}

type failingStore struct{}

func (failingStore) Take(context.Context, string, clepsydra.Quota, int64) (clepsydra.Result, error) {
	return clepsydra.Result{}, errStore
}

func TestFailLocalFallbackFailsOpen(t *testing.T) {
	fs := clepsydratest.NewFaultStore(memstore.New())
	l := newLimiter(t, fs, clepsydra.WithFailPolicy(clepsydra.FailLocal(failingStore{}, 1)))
	fs.FailNext(1, errStore)
	if d, _ := l.Allow(ctx, "k"); !d.OK() || !d.Degraded {
		t.Fatalf("got %+v, want a degraded admit", d)
	}
}

func TestStoreTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fs := clepsydratest.NewFaultStore(memstore.New())
		fs.SetLatency(time.Second)
		l := newLimiter(t, fs, clepsydra.WithStoreTimeout(20*time.Millisecond))
		start := time.Now()
		d, err := l.Allow(ctx, "k")
		if !errors.Is(err, clepsydra.ErrStoreTimeout) || !d.Degraded || !d.OK() {
			t.Fatalf("got %+v, %v", d, err)
		}
		if elapsed := time.Since(start); elapsed != 20*time.Millisecond {
			t.Fatalf("waited %v, want 20ms", elapsed)
		}
	})
}

func TestCallerCancellationIsNotTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fs := clepsydratest.NewFaultStore(memstore.New())
		fs.SetLatency(time.Second)
		l := newLimiter(t, fs, clepsydra.WithBreaker(clepsydra.BreakerConfig{ConsecutiveFailures: 1}))
		c, cancel := context.WithTimeout(ctx, 5*time.Millisecond)
		defer cancel()
		_, err := l.Allow(c, "k")
		if errors.Is(err, clepsydra.ErrStoreTimeout) || !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("err = %v, want the caller's deadline", err)
		}
		fs.SetLatency(0)
		if _, err := l.Allow(ctx, "k"); err != nil {
			t.Fatalf("breaker opened on caller cancellation: %v", err)
		}
	})
}

func TestBreaker(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fs := clepsydratest.NewFaultStore(memstore.New())
		var events []string
		hooks := &clepsydra.Hooks{OnBreakerState: func(e clepsydra.BreakerEvent) {
			events = append(events, e.From+">"+e.To)
		}}
		l := newLimiter(t, fs,
			clepsydra.WithBreaker(clepsydra.BreakerConfig{ConsecutiveFailures: 3, OpenFor: time.Second}),
			clepsydra.WithLimiterHooks(hooks))

		fs.FailNext(3, errStore)
		for range 3 {
			_, _ = l.Allow(ctx, "k")
		}
		calls := fs.Calls()
		if _, err := l.Allow(ctx, "k"); !errors.Is(err, clepsydra.ErrBreakerOpen) || fs.Calls() != calls {
			t.Fatalf("open breaker: err = %v, store calls %d -> %d", err, calls, fs.Calls())
		}

		time.Sleep(time.Second)
		fs.FailNext(1, errStore)
		if _, err := l.Allow(ctx, "k"); !errors.Is(err, errStore) {
			t.Fatalf("failed probe: %v", err)
		}
		if _, err := l.Allow(ctx, "k"); !errors.Is(err, clepsydra.ErrBreakerOpen) {
			t.Fatalf("reopened breaker: %v", err)
		}

		time.Sleep(time.Second)
		if _, err := l.Allow(ctx, "k"); err != nil {
			t.Fatalf("successful probe: %v", err)
		}
		if _, err := l.Allow(ctx, "k"); err != nil {
			t.Fatalf("closed breaker: %v", err)
		}
		want := "closed>open,open>half-open,half-open>open,open>half-open,half-open>closed"
		if got := strings.Join(events, ","); got != want {
			t.Fatalf("events %s\nwant   %s", got, want)
		}
	})
}

func TestBreakerResetsOnSuccess(t *testing.T) {
	fs := clepsydratest.NewFaultStore(memstore.New())
	l := newLimiter(t, fs, clepsydra.WithBreaker(clepsydra.BreakerConfig{ConsecutiveFailures: 2}))
	for range 5 {
		fs.FailNext(1, errStore)
		_, _ = l.Allow(ctx, "k")
		_ = l.Reset(ctx, "k")
		if _, err := l.Allow(ctx, "k"); err != nil {
			t.Fatalf("non-consecutive failures opened the breaker: %v", err)
		}
	}
}

func TestDenyCache(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fs := clepsydratest.NewFaultStore(memstore.New())
		var cached int
		hooks := &clepsydra.Hooks{OnDecision: func(_ context.Context, e clepsydra.DecisionEvent) {
			if e.DenyCached {
				cached++
			}
		}}
		l := newLimiter(t, fs, clepsydra.WithDenyCache(100), clepsydra.WithLimiterHooks(hooks))
		_, _ = l.AllowN(ctx, "k", 3)
		_, _ = l.Allow(ctx, "k")
		calls := fs.Calls()
		d, _ := l.Allow(ctx, "k")
		if d.OK() || d.RetryAfter != 100*time.Millisecond || fs.Calls() != calls || cached != 1 {
			t.Fatalf("cached deny: %+v, store calls %d -> %d, cached %d", d, calls, fs.Calls(), cached)
		}
		if d, _ = l.Peek(ctx, "k"); fs.Calls() != calls+1 || d.Remaining != 0 {
			t.Fatalf("peek bypasses cache: %+v", d)
		}
		time.Sleep(100 * time.Millisecond)
		if d, _ = l.Allow(ctx, "k"); !d.OK() {
			t.Fatalf("after RetryAfter: %+v", d)
		}
	})
}

func TestDenyCacheEviction(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := newLimiter(t, memstore.New(), clepsydra.WithDenyCache(2))
		for _, k := range []string{"a", "b", "c", "d"} {
			_, _ = l.AllowN(ctx, k, 3)
			_, _ = l.Allow(ctx, k)
			time.Sleep(time.Millisecond)
		}
		time.Sleep(200 * time.Millisecond)
		for _, k := range []string{"e", "f"} {
			_, _ = l.AllowN(ctx, k, 3)
			_, _ = l.Allow(ctx, k)
		}
		for _, k := range []string{"a", "e"} {
			if d, _ := l.Allow(ctx, k); k == "a" && !d.OK() || k == "e" && d.OK() {
				t.Fatalf("key %s: %+v", k, d)
			}
		}
	})
}

func TestHooks(t *testing.T) {
	var decisions []clepsydra.DecisionEvent
	var storeCalls []clepsydra.StoreEvent
	hooks := &clepsydra.Hooks{
		OnDecision:  func(_ context.Context, e clepsydra.DecisionEvent) { decisions = append(decisions, e) },
		OnStoreCall: func(e clepsydra.StoreEvent) { storeCalls = append(storeCalls, e) },
	}
	fs := clepsydratest.NewFaultStore(memstore.New())
	l := newLimiter(t, fs, clepsydra.WithLimiterHooks(hooks))
	_, _ = l.AllowN(ctx, "k", 2)
	fs.FailNext(1, errStore)
	_, _ = l.Allow(ctx, "k")
	want := []clepsydra.DecisionEvent{
		{Rule: "api", Outcome: clepsydra.OutcomeAllowed, Cost: 2},
		{Rule: "api", Outcome: clepsydra.OutcomeAllowed, Degraded: true, Cost: 1},
	}
	if len(decisions) != 2 || decisions[0] != want[0] || decisions[1] != want[1] {
		t.Fatalf("decisions = %+v", decisions)
	}
	if len(storeCalls) != 2 || storeCalls[0].Err != nil || !errors.Is(storeCalls[1].Err, errStore) || storeCalls[0].Rule != "api" {
		t.Fatalf("store calls = %+v", storeCalls)
	}
}

func TestLoggerIsRateLimited(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var buf bytes.Buffer
		logger := slog.New(slog.NewTextHandler(&buf, nil))
		fs := clepsydratest.NewFaultStore(memstore.New())
		l := newLimiter(t, fs,
			clepsydra.WithLimiterLogger(logger),
			clepsydra.WithBreaker(clepsydra.BreakerConfig{ConsecutiveFailures: 100}))
		fs.FailNext(5, errStore)
		for range 5 {
			_, _ = l.Allow(ctx, "k")
		}
		if n := strings.Count(buf.String(), "fail policy"); n != 1 {
			t.Fatalf("logged %d fail policy warnings in a burst, want 1:\n%s", n, buf.String())
		}
		time.Sleep(10 * time.Second)
		fs.FailNext(1, errStore)
		_, _ = l.Allow(ctx, "k")
		if n := strings.Count(buf.String(), "fail policy"); n != 2 {
			t.Fatalf("logged %d warnings after 10s, want 2", n)
		}
		if strings.Contains(buf.String(), "k ") {
			t.Fatal("log mentions the raw key")
		}
	})
}

func TestBreakerLogsStateChanges(t *testing.T) {
	var buf bytes.Buffer
	fs := clepsydratest.NewFaultStore(memstore.New())
	l := newLimiter(t, fs,
		clepsydra.WithLimiterLogger(slog.New(slog.NewTextHandler(&buf, nil))),
		clepsydra.WithBreaker(clepsydra.BreakerConfig{ConsecutiveFailures: 1}))
	fs.FailNext(1, errStore)
	_, _ = l.Allow(ctx, "k")
	if !strings.Contains(buf.String(), "to=open") {
		t.Fatalf("missing breaker log:\n%s", buf.String())
	}
}

func TestLimiterAllowAllocs(t *testing.T) {
	l := newLimiter(t, memstore.New())
	q := clepsydra.Quota{Rate: clepsydra.PerSecond(1_000_000), Burst: 1_000}
	if err := l.SetQuota(q); err != nil {
		t.Fatal(err)
	}
	_, _ = l.Allow(ctx, "existing")
	allocs := testing.AllocsPerRun(1000, func() {
		_, _ = l.Allow(ctx, "existing")
	})
	if allocs != 0 {
		t.Fatalf("Allow allocates %v times per call, want 0", allocs)
	}
}

func BenchmarkLimiterAllow(b *testing.B) {
	l, err := clepsydra.NewLimiter("api", memstore.New(), clepsydra.Quota{Rate: clepsydra.PerSecond(1_000_000), Burst: 1_000})
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	for b.Loop() {
		_, _ = l.Allow(ctx, "existing")
	}
}
