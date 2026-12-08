// SPDX-License-Identifier: Apache-2.0

//go:build integration

package redisstore

import (
	"context"
	"errors"
	"math/rand/v2"
	"net"
	"os"
	"strconv"
	"testing"
	"time"

	toxiclient "github.com/Shopify/toxiproxy/v2/client"
	"github.com/redis/go-redis/v9"
	"github.com/testcontainers/testcontainers-go"
	tcredis "github.com/testcontainers/testcontainers-go/modules/redis"
	"github.com/testcontainers/testcontainers-go/modules/toxiproxy"
	"github.com/testcontainers/testcontainers-go/network"

	"github.com/faiqunnabil/clepsydra"
	"github.com/faiqunnabil/clepsydra/clepsydratest"
	"github.com/faiqunnabil/clepsydra/internal/gcra"
)

const defaultImage = "redis:8-alpine"

func image() string {
	if img := os.Getenv("CLEPSYDRA_REDIS_IMAGE"); img != "" {
		return img
	}
	return defaultImage
}

func startRedis(t *testing.T) *redis.Client {
	t.Helper()
	ctx := context.Background()
	c, err := tcredis.Run(ctx, image())
	testcontainers.CleanupContainer(t, c)
	if err != nil {
		t.Fatalf("start %s: %v", image(), err)
	}
	uri, err := c.ConnectionString(ctx)
	if err != nil {
		t.Fatal(err)
	}
	opts, err := redis.ParseURL(uri)
	if err != nil {
		t.Fatal(err)
	}
	opts.ContextTimeoutEnabled = true
	client := redis.NewClient(opts)
	t.Cleanup(func() { _ = client.Close() })
	return client
}

func mustNew(t *testing.T, client redis.Scripter, opts ...Option) *Store {
	t.Helper()
	s, err := New(client, opts...)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestIntegrationConformance(t *testing.T) {
	client := startRedis(t)
	t.Run("TimeServer", func(t *testing.T) {
		s := mustNew(t, client)
		clepsydratest.StoreConformance(t, func(*testing.T) clepsydra.Store { return s })
	})
	t.Run("TimeClient", func(t *testing.T) {
		s := mustNew(t, client, WithTimeSource(TimeClient), WithKeyHashing(HashAlways))
		clepsydratest.StoreConformance(t, func(*testing.T) clepsydra.Store { return s })
	})
}

func TestIntegrationDifferentialAgainstGCRA(t *testing.T) {
	client := startRedis(t)
	s := mustNew(t, client, WithTimeSource(TimeClient))
	ctx := context.Background()
	rng := rand.New(rand.NewPCG(7, 13))
	sequences := 400
	if testing.Short() {
		sequences = 40
	}
	for seq := range sequences {
		interval := rng.Int64N(5_000) + 1
		burst := rng.Int64N(10) + 1
		q := clepsydra.Quota{Rate: clepsydra.Every(time.Duration(interval) * time.Microsecond), Burst: burst}
		key := "diff:" + strconv.Itoa(seq) + ":" + strconv.FormatInt(rng.Int64(), 36)
		now := time.Now().UnixMicro()
		var tat int64
		for step := range 25 {
			now += rng.Int64N(interval * (burst + 1))
			cost := rng.Int64N(burst + 1)
			s.now = func() int64 { return now }
			got, err := s.Take(ctx, key, q, cost)
			if err != nil {
				t.Fatal(err)
			}
			newTAT, want, _ := gcra.Take(tat, now, interval, interval*burst, cost)
			if want.Allowed && cost > 0 {
				tat = newTAT
			}
			if got.Allowed != want.Allowed || got.Remaining != want.Remaining ||
				got.RetryAfter != time.Duration(want.RetryAfter)*time.Microsecond ||
				got.ResetAfter != time.Duration(want.ResetAfter)*time.Microsecond {
				t.Fatalf("sequence %d step %d: redis %+v, gcra %+v", seq, step, got, want)
			}
		}
	}
}

func TestIntegrationKeyExpiresWhenFull(t *testing.T) {
	client := startRedis(t)
	s := mustNew(t, client, WithPrefix("ttl:"))
	ctx := context.Background()
	q := clepsydra.Quota{Rate: clepsydra.PerMinute(1), Burst: 3}
	if _, err := s.Take(ctx, "k", q, 2); err != nil {
		t.Fatal(err)
	}
	ttl, err := client.PTTL(ctx, "ttl:k").Result()
	if err != nil {
		t.Fatal(err)
	}
	if ttl < 119*time.Second || ttl > 120*time.Second {
		t.Fatalf("PTTL = %v, want about 2m", ttl)
	}
	if _, err := s.Take(ctx, "peek-only", q, 0); err != nil {
		t.Fatal(err)
	}
	if n, _ := client.Exists(ctx, "ttl:peek-only").Result(); n != 0 {
		t.Fatal("peek created a key")
	}
}

func TestIntegrationScriptCacheFlush(t *testing.T) {
	client := startRedis(t)
	s := mustNew(t, client)
	ctx := context.Background()
	if err := s.Preload(ctx); err != nil {
		t.Fatal(err)
	}
	if err := client.ScriptFlush(ctx).Err(); err != nil {
		t.Fatal(err)
	}
	q := clepsydra.Quota{Rate: clepsydra.PerSecond(1), Burst: 1}
	if r, err := s.Take(ctx, "after-flush", q, 1); err != nil || !r.Allowed {
		t.Fatalf("Take after SCRIPT FLUSH: %+v, %v", r, err)
	}
}

func TestIntegrationPreloadError(t *testing.T) {
	client := startRedis(t)
	s := mustNew(t, client)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := s.Preload(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Preload with canceled context = %v", err)
	}
}

func TestIntegrationFaultInjection(t *testing.T) {
	ctx := context.Background()
	nw, err := network.New(ctx)
	testcontainers.CleanupNetwork(t, nw)
	if err != nil {
		t.Fatal(err)
	}
	rc, err := tcredis.Run(ctx, image(), network.WithNetwork([]string{"redis"}, nw))
	testcontainers.CleanupContainer(t, rc)
	if err != nil {
		t.Fatal(err)
	}
	proxy, err := toxiproxy.Run(ctx, "ghcr.io/shopify/toxiproxy:2.12.0",
		toxiproxy.WithProxy("redis", "redis:6379"),
		network.WithNetwork([]string{"toxiproxy"}, nw))
	testcontainers.CleanupContainer(t, proxy)
	if err != nil {
		t.Fatal(err)
	}
	host, port, err := proxy.ProxiedEndpoint(8666)
	if err != nil {
		t.Fatal(err)
	}
	// A fresh connection per call, because toxics only affect new connections.
	client := redis.NewClient(&redis.Options{Addr: net.JoinHostPort(host, port), MaxRetries: -1, ConnMaxLifetime: time.Nanosecond, ContextTimeoutEnabled: true})
	t.Cleanup(func() { _ = client.Close() })
	uri, err := proxy.URI(ctx)
	if err != nil {
		t.Fatal(err)
	}
	p, err := toxiclient.NewClient(uri).Proxy("redis")
	if err != nil {
		t.Fatal(err)
	}

	store := mustNew(t, client)
	if err := store.Preload(ctx); err != nil {
		t.Fatal(err)
	}
	q := clepsydra.Quota{Rate: clepsydra.PerSecond(100), Burst: 10}
	limiter, err := clepsydra.NewLimiter("fault", store, q,
		clepsydra.WithStoreTimeout(200*time.Millisecond),
		clepsydra.WithFailPolicy(clepsydra.FailClosed()),
		clepsydra.WithBreaker(clepsydra.BreakerConfig{ConsecutiveFailures: 3, OpenFor: 500 * time.Millisecond}))
	if err != nil {
		t.Fatal(err)
	}
	if d, err := limiter.Allow(ctx, "k"); err != nil || !d.OK() {
		t.Fatalf("healthy: %+v, %v", d, err)
	}

	if _, err := p.AddToxic("slow", "latency", "downstream", 1, toxiclient.Attributes{"latency": 1000}); err != nil {
		t.Fatal(err)
	}
	d, err := limiter.Allow(ctx, "k")
	if !errors.Is(err, clepsydra.ErrStoreTimeout) || d.Outcome != clepsydra.OutcomeStoreUnavailable || !d.Degraded {
		t.Fatalf("slow redis: %+v, %v", d, err)
	}
	for range 2 {
		_, _ = limiter.Allow(ctx, "k")
	}
	start := time.Now()
	if _, err := limiter.Allow(ctx, "k"); !errors.Is(err, clepsydra.ErrBreakerOpen) || time.Since(start) > 10*time.Millisecond {
		t.Fatalf("open breaker: err = %v after %v", err, time.Since(start))
	}

	if err := p.RemoveToxic("slow"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(600 * time.Millisecond)
	deadline := time.Now().Add(5 * time.Second)
	for {
		d, err := limiter.Allow(ctx, "k")
		if err == nil && d.OK() && !d.Degraded {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("did not recover: %+v, %v", d, err)
		}
		time.Sleep(100 * time.Millisecond)
	}
}
