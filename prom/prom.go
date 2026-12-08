// SPDX-License-Identifier: Apache-2.0

// Package prom exports clepsydra metrics to Prometheus.
//
// Metrics turns clepsydra.Hooks events into counters, gauges and a
// histogram, and reads live values from watched shedders and memstores at
// scrape time. Labels carry rule, shedder and outcome names only, never
// keys, addresses or paths, so cardinality stays bounded.
package prom

import (
	"context"
	"errors"
	"sync"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/faiqunnabil/clepsydra"
	"github.com/faiqunnabil/clepsydra/memstore"
)

// DefaultStoreBuckets are the store latency histogram buckets in seconds,
// from 100µs for memory and local Redis to 1s for a struggling store.
var DefaultStoreBuckets = []float64{0.0001, 0.00025, 0.0005, 0.001, 0.0025, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1}

// Metrics is a prometheus.Collector fed by clepsydra hooks. It is safe for
// concurrent use.
type Metrics struct {
	decisions     *prometheus.CounterVec
	storeDuration *prometheus.HistogramVec
	breaker       *prometheus.GaugeVec
	denyHits      *prometheus.CounterVec
	rejected      *prometheus.CounterVec
	rtt           *prometheus.GaugeVec

	shedLimit    *prometheus.Desc
	shedInflight *prometheus.Desc
	memKeys      *prometheus.Desc
	memEvictions *prometheus.Desc

	mu        sync.Mutex
	shedders  []*clepsydra.Shedder
	memstores []*memstore.Store

	hooks clepsydra.Hooks
}

// New returns Metrics with no shedders or memstores watched.
func New() *Metrics {
	m := &Metrics{
		decisions: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "clepsydra_decisions_total",
			Help: "Rate limit decisions by rule, outcome and whether the fail policy decided.",
		}, []string{"rule", "outcome", "degraded"}),
		storeDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "clepsydra_store_duration_seconds",
			Help:    "Store call latency by rule and result (ok, error or timeout).",
			Buckets: DefaultStoreBuckets,
		}, []string{"rule", "result"}),
		breaker: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "clepsydra_breaker_state",
			Help: "Store circuit breaker state: 0 closed, 1 half-open, 2 open.",
		}, []string{"rule"}),
		denyHits: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "clepsydra_deny_cache_hits_total",
			Help: "Denials answered by the local deny cache without a store call.",
		}, []string{"rule"}),
		rejected: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "clepsydra_shedder_rejected_total",
			Help: "Requests rejected by a shedder, by priority.",
		}, []string{"shedder", "priority"}),
		rtt: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "clepsydra_shedder_rtt_seconds",
			Help: "Round-trip time of the last closed shedder window: short is the average, min the fastest sample.",
		}, []string{"shedder", "kind"}),
		shedLimit: prometheus.NewDesc("clepsydra_shedder_limit",
			"Current concurrency limit.", []string{"shedder"}, nil),
		shedInflight: prometheus.NewDesc("clepsydra_shedder_inflight",
			"Requests holding a shedder slot.", []string{"shedder"}, nil),
		memKeys: prometheus.NewDesc("clepsydra_memstore_keys",
			"Keys held by memstore, including expired ones not yet removed.", nil, nil),
		memEvictions: prometheus.NewDesc("clepsydra_memstore_evictions_total",
			"Keys removed by memstore: expired, or evicted under pressure from the key cap.", []string{"reason"}, nil),
	}
	m.hooks = clepsydra.Hooks{
		OnDecision:     m.onDecision,
		OnStoreCall:    m.onStoreCall,
		OnLimitChange:  m.onLimitChange,
		OnShed:         m.onShed,
		OnBreakerState: m.onBreakerState,
	}
	return m
}

// Hooks returns the hooks that feed these metrics. Pass the same value to
// clepsydra.WithLimiterHooks, clepsydra.WithShedderHooks and
// clepsydra.WithGateHooks.
func (m *Metrics) Hooks() *clepsydra.Hooks { return &m.hooks }

// WatchShedder reports the shedder's current limit and in-flight count,
// read at scrape time.
func (m *Metrics) WatchShedder(s *clepsydra.Shedder) {
	m.mu.Lock()
	m.shedders = append(m.shedders, s)
	m.mu.Unlock()
}

// WatchMemstore reports the store's key count and evictions, read at
// scrape time. Watch at most one memstore per Metrics, as their series
// carry no label to tell them apart.
func (m *Metrics) WatchMemstore(s *memstore.Store) {
	m.mu.Lock()
	m.memstores = append(m.memstores, s)
	m.mu.Unlock()
}

func (m *Metrics) onDecision(_ context.Context, e clepsydra.DecisionEvent) {
	degraded := "false"
	if e.Degraded {
		degraded = "true"
	}
	m.decisions.WithLabelValues(e.Rule, e.Outcome.String(), degraded).Inc()
	if e.DenyCached {
		m.denyHits.WithLabelValues(e.Rule).Inc()
	}
}

func (m *Metrics) onStoreCall(e clepsydra.StoreEvent) {
	result := "ok"
	switch {
	case errors.Is(e.Err, clepsydra.ErrStoreTimeout) || errors.Is(e.Err, context.DeadlineExceeded):
		result = "timeout"
	case e.Err != nil:
		result = "error"
	}
	m.storeDuration.WithLabelValues(e.Rule, result).Observe(e.Duration.Seconds())
}

func (m *Metrics) onLimitChange(e clepsydra.LimitEvent) {
	if e.Window.Samples == 0 {
		return
	}
	m.rtt.WithLabelValues(e.Shedder, "short").Set(e.Window.AvgRTT.Seconds())
	m.rtt.WithLabelValues(e.Shedder, "min").Set(e.Window.MinRTT.Seconds())
}

func (m *Metrics) onShed(e clepsydra.ShedEvent) {
	m.rejected.WithLabelValues(e.Shedder, priorityLabel(e.Priority)).Inc()
}

func (m *Metrics) onBreakerState(e clepsydra.BreakerEvent) {
	state := 0.0
	switch e.To {
	case "half-open":
		state = 1
	case "open":
		state = 2
	}
	m.breaker.WithLabelValues(e.Rule).Set(state)
}

func priorityLabel(p clepsydra.Priority) string {
	switch p {
	case clepsydra.PriorityCritical:
		return "critical"
	case clepsydra.PrioritySheddable:
		return "sheddable"
	default:
		return "default"
	}
}

// Describe implements prometheus.Collector.
func (m *Metrics) Describe(ch chan<- *prometheus.Desc) {
	m.decisions.Describe(ch)
	m.storeDuration.Describe(ch)
	m.breaker.Describe(ch)
	m.denyHits.Describe(ch)
	m.rejected.Describe(ch)
	m.rtt.Describe(ch)
	ch <- m.shedLimit
	ch <- m.shedInflight
	ch <- m.memKeys
	ch <- m.memEvictions
}

// Collect implements prometheus.Collector.
func (m *Metrics) Collect(ch chan<- prometheus.Metric) {
	m.decisions.Collect(ch)
	m.storeDuration.Collect(ch)
	m.breaker.Collect(ch)
	m.denyHits.Collect(ch)
	m.rejected.Collect(ch)
	m.rtt.Collect(ch)

	m.mu.Lock()
	shedders, memstores := m.shedders, m.memstores
	m.mu.Unlock()
	for _, s := range shedders {
		ch <- prometheus.MustNewConstMetric(m.shedLimit, prometheus.GaugeValue, float64(s.CurrentLimit()), s.Name())
		ch <- prometheus.MustNewConstMetric(m.shedInflight, prometheus.GaugeValue, float64(s.InFlight()), s.Name())
	}
	for _, s := range memstores {
		expired, pressure := s.Evictions()
		ch <- prometheus.MustNewConstMetric(m.memKeys, prometheus.GaugeValue, float64(s.Len()))
		ch <- prometheus.MustNewConstMetric(m.memEvictions, prometheus.CounterValue, float64(expired), "expired")
		ch <- prometheus.MustNewConstMetric(m.memEvictions, prometheus.CounterValue, float64(pressure), "pressure")
	}
}
