// SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"
	"math"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/faiqunnabil/clepsydra"
	"github.com/faiqunnabil/clepsydra/httpgate"
	"github.com/faiqunnabil/clepsydra/memstore"
)

// server simulates a service with a fixed number of workers ("CPU"). A
// request waits for a free worker, as goroutines pile up in a real server,
// then holds it for a lognormal service time.
type server struct {
	workers  chan struct{}
	median   time.Duration
	sigma    float64
	slowdown atomic.Uint64
}

func newServer(workers int, median time.Duration, sigma float64) *server {
	s := &server{workers: make(chan struct{}, workers), median: median, sigma: sigma}
	s.setSlowdown(1)
	return s
}

func (s *server) setSlowdown(f float64) { s.slowdown.Store(math.Float64bits(f)) }

// capacity is the throughput in requests per second at full utilization.
func (s *server) capacity() float64 {
	mean := s.median.Seconds() * math.Exp(s.sigma*s.sigma/2)
	return float64(cap(s.workers)) / mean
}

func (s *server) ServeHTTP(w http.ResponseWriter, _ *http.Request) {
	s.workers <- struct{}{}
	f := math.Float64frombits(s.slowdown.Load())
	time.Sleep(time.Duration(float64(s.median) * math.Exp(s.sigma*normal()) * f))
	<-s.workers
	w.WriteHeader(http.StatusOK)
}

//nolint:gosec // simulation randomness, not security
func normal() float64 { return rand.NormFloat64() }

//nolint:gosec // simulation randomness, not security
func uniform() float64 { return rand.Float64() }

// configs are the protections compared in every scenario.
var configs = []string{"none", "static", "static-2x", "gradient2", "gradient2-priority"}

// protect wraps srv with the named protection. With perClient set, a
// per-client rate limit of perClient requests per second is added.
func protect(name string, srv *server, perClient int64) (http.Handler, *clepsydra.Shedder, error) {
	var limit clepsydra.Limit
	switch name {
	case "none":
		return srv, nil, nil
	case "static":
		limit = clepsydra.Fixed(cap(srv.workers))
	case "static-2x":
		limit = clepsydra.Fixed(2 * cap(srv.workers))
	case "gradient2", "gradient2-priority":
		var err error
		if limit, err = clepsydra.Gradient2(clepsydra.Gradient2Config{}); err != nil {
			return nil, nil, err
		}
	default:
		return nil, nil, fmt.Errorf("unknown config %q", name)
	}
	shedder, err := clepsydra.NewShedder(limit, clepsydra.WithShedderName(name))
	if err != nil {
		return nil, nil, err
	}
	gate, err := clepsydra.NewGate(clepsydra.WithShedder(shedder))
	if err != nil {
		return nil, nil, err
	}
	var opts []httpgate.Option
	if perClient > 0 {
		perKey, err := clepsydra.NewLimiter("per-client", memstore.New(),
			clepsydra.Quota{Rate: clepsydra.PerSecond(perClient), Burst: perClient})
		if err != nil {
			return nil, nil, err
		}
		opts = append(opts, httpgate.WithRules(httpgate.Rule{Limiter: perKey, Key: httpgate.Header(headerClient)}))
	}
	if name == "gradient2-priority" {
		opts = append(opts, httpgate.WithPriority(func(r *http.Request) clepsydra.Priority {
			p, _ := strconv.ParseUint(r.Header.Get(headerPriority), 10, 8)
			return clepsydra.Priority(p)
		}))
	}
	return httpgate.Middleware(gate, opts...)(srv), shedder, nil
}

const (
	headerClient   = "X-Client"
	headerPriority = "X-Priority"
	abuser         = "abuser"
	normalClients  = 100
)

// profile returns the offered load as a fraction of capacity, and the
// service time multiplier, at scenario time t.
type profile func(t time.Duration) (load, slowdown float64)

type scenario struct {
	id, desc string
	duration time.Duration
	profile  profile
	// disturbance is the scenario time span after which recovery is measured.
	disturbStart, disturbEnd time.Duration
	// abuse sends half the traffic from one client and adds a per-client rule.
	abuse bool
}

var scenarios = []scenario{
	{
		id: "S1", desc: "steady at 70% of capacity", duration: 60 * time.Second,
		profile: func(time.Duration) (float64, float64) { return 0.7, 1 },
	},
	{
		id: "S2", desc: "ramp from 50% to 200% of capacity over 90s, then hold 30s", duration: 120 * time.Second,
		profile: func(t time.Duration) (float64, float64) {
			return min(2, 0.5+1.5*t.Seconds()/90), 1
		},
	},
	{
		id: "S3", desc: "70% of capacity, dependency 3x slower from 30s to 90s", duration: 150 * time.Second,
		disturbStart: 30 * time.Second, disturbEnd: 90 * time.Second,
		profile: func(t time.Duration) (float64, float64) {
			if t >= 30*time.Second && t < 90*time.Second {
				return 0.7, 3
			}
			return 0.7, 1
		},
	},
	{
		id: "S4", desc: "70% of capacity, 5x spike from 30s to 40s", duration: 90 * time.Second,
		disturbStart: 30 * time.Second, disturbEnd: 40 * time.Second,
		profile: func(t time.Duration) (float64, float64) {
			if t >= 30*time.Second && t < 40*time.Second {
				return 3.5, 1
			}
			return 0.7, 1
		},
	},
	{
		id: "S5", desc: "100% of capacity, one client sends half of it, per-client rule", duration: 60 * time.Second,
		abuse:   true,
		profile: func(time.Duration) (float64, float64) { return 1, 1 },
	},
}

// sample is one request. at is its scheduled send time from the start of
// the run; latency is measured from that time, not from the actual send,
// so a late generator cannot hide queueing (coordinated omission).
type sample struct {
	at       time.Duration
	latency  time.Duration
	status   int
	priority clepsydra.Priority
	abuser   bool
}

// tick is the shedder state sampled once per second.
type tick struct {
	limit, inflight int
}

// priorityOf draws 10% critical, 60% default and 30% sheddable traffic.
func priorityOf(u float64) clepsydra.Priority {
	switch {
	case u < 0.1:
		return clepsydra.PriorityCritical
	case u < 0.7:
		return clepsydra.PriorityDefault
	default:
		return clepsydra.PrioritySheddable
	}
}

// run drives h with open-loop Poisson arrivals following sc. scale
// stretches or shrinks scenario time; service times are never scaled.
func run(sc scenario, srv *server, h http.Handler, shedder *clepsydra.Shedder, scale float64) ([]sample, []tick) {
	var (
		mu      sync.Mutex
		samples []sample
		ticks   []tick
		wg      sync.WaitGroup
	)
	capacity := srv.capacity()
	total := time.Duration(float64(sc.duration) * scale)
	start := time.Now()
	var next time.Duration
	nextTick := time.Duration(0)
	for next < total {
		scenarioTime := time.Duration(float64(next) / scale)
		load, slow := sc.profile(scenarioTime)
		srv.setSlowdown(slow)
		for next >= nextTick {
			t := tick{}
			if shedder != nil {
				t = tick{limit: shedder.CurrentLimit(), inflight: shedder.InFlight()}
			}
			ticks = append(ticks, t)
			nextTick += time.Duration(float64(time.Second) * scale)
		}
		if d := time.Until(start.Add(next)); d > 0 {
			time.Sleep(d)
		}

		s := sample{at: scenarioTime, priority: priorityOf(uniform())}
		client := "client-" + strconv.Itoa(int(uniform()*normalClients))
		if sc.abuse && uniform() < 0.5 {
			client, s.abuser = abuser, true
		}
		sched := start.Add(next)
		wg.Go(func() {
			req := httptest.NewRequest(http.MethodGet, "/", http.NoBody)
			req.Header.Set(headerClient, client)
			req.Header.Set(headerPriority, strconv.Itoa(int(s.priority)))
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			s.latency = time.Since(sched)
			s.status = rec.Code
			mu.Lock()
			samples = append(samples, s)
			mu.Unlock()
		})

		next += time.Duration(-math.Log(1-uniform()) / (load * capacity) * float64(time.Second))
	}
	wg.Wait()
	srv.setSlowdown(1)
	return samples, ticks
}
