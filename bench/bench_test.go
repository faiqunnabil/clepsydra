// SPDX-License-Identifier: Apache-2.0

// Package bench compares clepsydra with other Go rate limiters and adaptive
// concurrency limiters under identical conditions. Run it with
//
//	go test -run '^$' -bench . -benchmem -count 10 ./...
//
// Redis benchmarks run only when CLEPSYDRA_BENCH_REDIS holds an address.
package bench

import (
	"context"
	"fmt"
	"os"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/failsafe-go/failsafe-go/adaptivelimiter"
	"github.com/go-redis/redis_rate/v10"
	"github.com/redis/go-redis/v9"
	"github.com/sethvargo/go-limiter/memorystore"
	ulule "github.com/ulule/limiter/v3"
	ulmemory "github.com/ulule/limiter/v3/drivers/store/memory"
	"golang.org/x/time/rate"

	"github.com/faiqunnabil/clepsydra"
	"github.com/faiqunnabil/clepsydra/memstore"
	"github.com/faiqunnabil/clepsydra/redisstore"
)

const numKeys = 10_000

var keys = func() []string {
	k := make([]string, numKeys)
	for i := range k {
		k[i] = fmt.Sprintf("user-%05d", i)
	}
	return k
}()

// quota is the limit every library enforces: count per period, with a burst.
type quota struct {
	count  int
	period time.Duration
	burst  int
}

// interval is the time between requests at the sustained rate.
func (q quota) interval() time.Duration { return q.period / time.Duration(q.count) }

// window sizes a fixed window or interval refill holding burst requests so
// that its long-run rate matches the quota.
func (q quota) window() time.Duration { return q.interval() * time.Duration(q.burst) }

var (
	// generous admits every request and keeps every key's state live: each
	// key is revisited faster than it refills, so no store sees an idle key
	// it could evict. This measures the steady path for an existing key.
	generous = quota{count: 100, period: time.Second, burst: 1 << 20}
	// strict admits one request per key per hour, so a benchmark run never
	// sees a refill. This measures the deny path.
	strict = quota{count: 1, period: time.Hour, burst: 1}
)

type allowFunc func(ctx context.Context, key string) bool

type library struct {
	name string
	new  func(tb testing.TB, q quota) allowFunc
}

var memoryLibraries = []library{
	{"clepsydra", newClepsydra},
	{"x-time-rate", newXTimeRate},
	{"sethvargo-go-limiter", newSethvargo},
	{"ulule-limiter", newUlule},
}

func newClepsydra(tb testing.TB, q quota) allowFunc {
	l, err := clepsydra.NewLimiter("bench", memstore.New(),
		clepsydra.Quota{Rate: clepsydra.Rate{Count: int64(q.count), Period: q.period}, Burst: int64(q.burst)})
	if err != nil {
		tb.Fatal(err)
	}
	return func(ctx context.Context, key string) bool {
		d, err := l.Allow(ctx, key)
		return err == nil && d.OK()
	}
}

// newXTimeRate keeps one rate.Limiter per key in a sync.Map, the usual way
// to make x/time/rate per-key. It never evicts keys.
func newXTimeRate(_ testing.TB, q quota) allowFunc {
	var m sync.Map
	limit := rate.Every(q.interval())
	return func(_ context.Context, key string) bool {
		v, ok := m.Load(key)
		if !ok {
			v, _ = m.LoadOrStore(key, rate.NewLimiter(limit, q.burst))
		}
		return v.(*rate.Limiter).Allow()
	}
}

// newSethvargo grants Tokens per Interval, so the burst is the per-interval
// count.
func newSethvargo(tb testing.TB, q quota) allowFunc {
	s, err := memorystore.New(&memorystore.Config{Tokens: uint64(q.burst), Interval: q.window()})
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() { _ = s.Close(context.Background()) })
	return func(ctx context.Context, key string) bool {
		_, _, _, ok, err := s.Take(ctx, key)
		return err == nil && ok
	}
}

// newUlule counts requests in fixed windows; it has no burst parameter, so
// the window holds burst requests.
func newUlule(_ testing.TB, q quota) allowFunc {
	l := ulule.New(ulmemory.NewStore(), ulule.Rate{Period: q.window(), Limit: int64(q.burst)})
	return func(ctx context.Context, key string) bool {
		c, err := l.Get(ctx, key)
		return err == nil && !c.Reached
	}
}

func TestLibrariesEnforceStrictQuota(t *testing.T) {
	ctx := context.Background()
	for _, lib := range memoryLibraries {
		t.Run(lib.name, func(t *testing.T) {
			allow := lib.new(t, strict)
			if !allow(ctx, "k") {
				t.Fatal("first request denied")
			}
			if allow(ctx, "k") {
				t.Fatal("second request allowed")
			}
			if !allow(ctx, "other") {
				t.Fatal("other key denied")
			}
		})
	}
}

func BenchmarkAllow(b *testing.B) {
	ctx := context.Background()
	for _, lib := range memoryLibraries {
		b.Run(lib.name+"/serial", func(b *testing.B) {
			allow := lib.new(b, generous)
			b.ReportAllocs()
			i := 0
			for b.Loop() {
				allow(ctx, keys[i%numKeys])
				i++
			}
		})
		b.Run(lib.name+"/parallel", func(b *testing.B) {
			allow := lib.new(b, generous)
			var seed atomic.Int64
			b.ReportAllocs()
			b.RunParallel(func(pb *testing.PB) {
				i := int(seed.Add(7919))
				for pb.Next() {
					allow(ctx, keys[i%numKeys])
					i++
				}
			})
		})
	}
}

func BenchmarkDeny(b *testing.B) {
	ctx := context.Background()
	for _, lib := range memoryLibraries {
		b.Run(lib.name, func(b *testing.B) {
			allow := lib.new(b, strict)
			allow(ctx, "abuser")
			b.ReportAllocs()
			for b.Loop() {
				if allow(ctx, "abuser") {
					b.Fatal("request allowed over quota")
				}
			}
		})
	}
}

func BenchmarkRedis(b *testing.B) {
	addr := os.Getenv("CLEPSYDRA_BENCH_REDIS")
	if addr == "" {
		b.Skip("CLEPSYDRA_BENCH_REDIS not set")
	}
	ctx := context.Background()
	client := redis.NewClient(&redis.Options{Addr: addr, PoolSize: 64, ContextTimeoutEnabled: true})
	b.Cleanup(func() { _ = client.Close() })
	if err := client.FlushDB(ctx).Err(); err != nil {
		b.Fatal(err)
	}

	store, err := redisstore.New(client)
	if err != nil {
		b.Fatal(err)
	}
	cl, err := clepsydra.NewLimiter("bench", store,
		clepsydra.Quota{Rate: clepsydra.Rate{Count: int64(generous.count), Period: generous.period}, Burst: int64(generous.burst)},
		clepsydra.WithStoreTimeout(time.Second))
	if err != nil {
		b.Fatal(err)
	}
	rr := redis_rate.NewLimiter(client)
	rrLimit := redis_rate.Limit{Rate: generous.count, Burst: generous.burst, Period: generous.period}

	libs := []struct {
		name  string
		allow allowFunc
	}{
		{"clepsydra-redisstore", func(ctx context.Context, key string) bool {
			d, err := cl.Allow(ctx, key)
			return err == nil && d.OK()
		}},
		{"redis_rate", func(ctx context.Context, key string) bool {
			r, err := rr.Allow(ctx, key, rrLimit)
			return err == nil && r.Allowed > 0
		}},
	}
	for _, lib := range libs {
		b.Run(lib.name+"/serial", func(b *testing.B) {
			lat := make([]time.Duration, 0, 1<<16)
			i := 0
			b.ReportAllocs()
			for b.Loop() {
				start := time.Now()
				lib.allow(ctx, keys[i%numKeys])
				lat = append(lat, time.Since(start))
				i++
			}
			reportPercentiles(b, lat)
		})
		b.Run(lib.name+"/parallel", func(b *testing.B) {
			var seed atomic.Int64
			b.ReportAllocs()
			b.RunParallel(func(pb *testing.PB) {
				i := int(seed.Add(7919))
				for pb.Next() {
					lib.allow(ctx, keys[i%numKeys])
					i++
				}
			})
		})
	}
}

func reportPercentiles(b *testing.B, lat []time.Duration) {
	if len(lat) == 0 {
		return
	}
	slices.Sort(lat)
	b.ReportMetric(float64(lat[len(lat)/2].Nanoseconds()), "p50-ns")
	b.ReportMetric(float64(lat[len(lat)*99/100].Nanoseconds()), "p99-ns")
}

// cycleFunc acquires a slot, releases it as a success, and reports whether
// the slot was granted.
type cycleFunc func() bool

var shedders = []struct {
	name string
	new  func(tb testing.TB) cycleFunc
}{
	{"clepsydra-gradient2", func(tb testing.TB) cycleFunc {
		limit, err := clepsydra.Gradient2(clepsydra.Gradient2Config{Initial: 1 << 16, Max: 1 << 16})
		if err != nil {
			tb.Fatal(err)
		}
		s, err := clepsydra.NewShedder(limit)
		if err != nil {
			tb.Fatal(err)
		}
		return func() bool {
			tok, ok := s.Acquire(clepsydra.PriorityDefault)
			tok.Done(clepsydra.SignalSuccess)
			return ok
		}
	}},
	{"failsafe-go-adaptivelimiter", func(_ testing.TB) cycleFunc {
		l := adaptivelimiter.NewBuilder[any]().WithLimits(1, 1<<16, 1<<16).Build()
		return func() bool {
			p, ok := l.TryAcquirePermit()
			if ok {
				p.Record()
			}
			return ok
		}
	}},
}

func TestSheddersAdmitUnderLimit(t *testing.T) {
	for _, s := range shedders {
		t.Run(s.name, func(t *testing.T) {
			if !s.new(t)() {
				t.Fatal("acquire rejected under the limit")
			}
		})
	}
}

func BenchmarkShedder(b *testing.B) {
	for _, s := range shedders {
		b.Run(s.name+"/serial", func(b *testing.B) {
			cycle := s.new(b)
			b.ReportAllocs()
			for b.Loop() {
				cycle()
			}
		})
		b.Run(s.name+"/parallel", func(b *testing.B) {
			cycle := s.new(b)
			b.ReportAllocs()
			b.RunParallel(func(pb *testing.PB) {
				for pb.Next() {
					cycle()
				}
			})
		})
	}
}
