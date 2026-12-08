// SPDX-License-Identifier: Apache-2.0

package prom_test

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/prometheus/common/expfmt"

	"github.com/faiqunnabil/clepsydra"
	"github.com/faiqunnabil/clepsydra/clepsydratest"
	"github.com/faiqunnabil/clepsydra/memstore"
	"github.com/faiqunnabil/clepsydra/prom"
)

var ctx = context.Background()

func TestDecisionsAndDenyCache(t *testing.T) {
	m := prom.New()
	l, err := clepsydra.NewLimiter("per-user", memstore.New(), clepsydra.Quota{Rate: clepsydra.PerMinute(1), Burst: 1},
		clepsydra.WithLimiterHooks(m.Hooks()), clepsydra.WithDenyCache(100))
	if err != nil {
		t.Fatal(err)
	}
	for range 3 {
		_, _ = l.Allow(ctx, "secret-user-key")
	}
	want := `
# HELP clepsydra_decisions_total Rate limit decisions by rule, outcome and whether the fail policy decided.
# TYPE clepsydra_decisions_total counter
clepsydra_decisions_total{degraded="false",outcome="allowed",rule="per-user"} 1
clepsydra_decisions_total{degraded="false",outcome="rate_limited",rule="per-user"} 2
# HELP clepsydra_deny_cache_hits_total Denials answered by the local deny cache without a store call.
# TYPE clepsydra_deny_cache_hits_total counter
clepsydra_deny_cache_hits_total{rule="per-user"} 1
`
	if err := testutil.CollectAndCompare(m, strings.NewReader(want), "clepsydra_decisions_total", "clepsydra_deny_cache_hits_total"); err != nil {
		t.Fatal(err)
	}
	if out := gather(t, m); strings.Contains(out, "secret-user-key") {
		t.Fatal("metrics leak a raw key")
	}
}

func gather(t *testing.T, c prometheus.Collector) string {
	t.Helper()
	reg := prometheus.NewPedanticRegistry()
	reg.MustRegister(c)
	families, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	enc := expfmt.NewEncoder(&buf, expfmt.NewFormat(expfmt.TypeTextPlain))
	for _, f := range families {
		if err := enc.Encode(f); err != nil {
			t.Fatal(err)
		}
	}
	return buf.String()
}

func TestStoreCallsAndBreaker(t *testing.T) {
	m := prom.New()
	fs := clepsydratest.NewFaultStore(memstore.New())
	l, err := clepsydra.NewLimiter("per-ip", fs, clepsydra.Quota{Rate: clepsydra.PerSecond(10), Burst: 10},
		clepsydra.WithLimiterHooks(m.Hooks()),
		clepsydra.WithStoreTimeout(20*time.Millisecond),
		clepsydra.WithBreaker(clepsydra.BreakerConfig{ConsecutiveFailures: 2, OpenFor: time.Hour}))
	if err != nil {
		t.Fatal(err)
	}
	_, _ = l.Allow(ctx, "k")
	fs.FailNext(1, errors.New("down"))
	_, _ = l.Allow(ctx, "k")
	fs.SetLatency(100 * time.Millisecond)
	_, _ = l.Allow(ctx, "k")

	out := gather(t, m)
	for _, want := range []string{
		`clepsydra_store_duration_seconds_count{result="ok",rule="per-ip"} 1`,
		`clepsydra_store_duration_seconds_count{result="error",rule="per-ip"} 1`,
		`clepsydra_store_duration_seconds_count{result="timeout",rule="per-ip"} 1`,
		`clepsydra_breaker_state{rule="per-ip"} 2`,
		`clepsydra_decisions_total{degraded="true",outcome="allowed",rule="per-ip"} 2`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %s in\n%s", want, out)
		}
	}
}

func TestShedderMetrics(t *testing.T) {
	m := prom.New()
	s, err := clepsydra.NewShedder(clepsydra.Fixed(2), clepsydra.WithShedderName("api"),
		clepsydra.WithShedderHooks(m.Hooks()), clepsydra.WithWindow(time.Nanosecond, time.Nanosecond, 1))
	if err != nil {
		t.Fatal(err)
	}
	m.WatchShedder(s)
	time.Sleep(20 * time.Millisecond)

	a, _ := s.Acquire(clepsydra.PriorityCritical)
	b, _ := s.Acquire(clepsydra.PriorityCritical)
	for _, p := range []clepsydra.Priority{clepsydra.PriorityCritical, clepsydra.PriorityDefault, clepsydra.PrioritySheddable} {
		if _, ok := s.Acquire(p); ok {
			t.Fatalf("priority %v admitted over the limit", p)
		}
	}
	out := gather(t, m)
	for _, want := range []string{
		`clepsydra_shedder_limit{shedder="api"} 2`,
		`clepsydra_shedder_inflight{shedder="api"} 2`,
		`clepsydra_shedder_rejected_total{priority="critical",shedder="api"} 1`,
		`clepsydra_shedder_rejected_total{priority="default",shedder="api"} 1`,
		`clepsydra_shedder_rejected_total{priority="sheddable",shedder="api"} 1`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %s in\n%s", want, out)
		}
	}

	time.Sleep(5 * time.Millisecond)
	a.Done(clepsydra.SignalSuccess)
	b.Done(clepsydra.SignalDropped)
	out = gather(t, m)
	for _, want := range []string{
		`clepsydra_shedder_inflight{shedder="api"} 0`,
		`clepsydra_shedder_rtt_seconds{kind="short",shedder="api"}`,
		`clepsydra_shedder_rtt_seconds{kind="min",shedder="api"}`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %s in\n%s", want, out)
		}
	}
}

func TestMemstoreMetrics(t *testing.T) {
	m := prom.New()
	s := memstore.New(memstore.WithMaxKeys(1), memstore.WithShards(1))
	m.WatchMemstore(s)
	q := clepsydra.Quota{Rate: clepsydra.PerHour(1), Burst: 5}
	for _, k := range []string{"a", "b", "c"} {
		if _, err := s.Take(ctx, k, q, 1); err != nil {
			t.Fatal(err)
		}
	}
	want := `
# HELP clepsydra_memstore_evictions_total Keys removed by memstore: expired, or evicted under pressure from the key cap.
# TYPE clepsydra_memstore_evictions_total counter
clepsydra_memstore_evictions_total{reason="expired"} 0
clepsydra_memstore_evictions_total{reason="pressure"} 2
# HELP clepsydra_memstore_keys Keys held by memstore, including expired ones not yet removed.
# TYPE clepsydra_memstore_keys gauge
clepsydra_memstore_keys 1
`
	if err := testutil.CollectAndCompare(m, strings.NewReader(want), "clepsydra_memstore_keys", "clepsydra_memstore_evictions_total"); err != nil {
		t.Fatal(err)
	}
}

func TestBreakerStates(t *testing.T) {
	m := prom.New()
	h := m.Hooks()
	for to, want := range map[string]string{"closed": "0", "half-open": "1", "open": "2"} {
		h.OnBreakerState(clepsydra.BreakerEvent{Rule: "r", To: to})
		if line := `clepsydra_breaker_state{rule="r"} ` + want; !strings.Contains(gather(t, m), line) {
			t.Errorf("%s: missing %s", to, line)
		}
	}
}

func TestEmptyWindowKeepsRTT(t *testing.T) {
	m := prom.New()
	m.Hooks().OnLimitChange(clepsydra.LimitEvent{Shedder: "api", Window: clepsydra.Window{Dropped: 3}})
	if strings.Contains(gather(t, m), "clepsydra_shedder_rtt_seconds") {
		t.Fatal("a window without samples must not report RTT")
	}
}

func TestPedanticRegistration(t *testing.T) {
	m := prom.New()
	m.WatchShedder(mustShedder(t))
	m.WatchMemstore(memstore.New())
	problems, err := testutil.GatherAndLint(registry(t, m))
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range problems {
		t.Errorf("%s: %s", p.Metric, p.Text)
	}
}

func mustShedder(t *testing.T) *clepsydra.Shedder {
	t.Helper()
	s, err := clepsydra.NewShedder(clepsydra.Fixed(10))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func registry(t *testing.T, c prometheus.Collector) *prometheus.Registry {
	t.Helper()
	reg := prometheus.NewPedanticRegistry()
	reg.MustRegister(c)
	return reg
}
