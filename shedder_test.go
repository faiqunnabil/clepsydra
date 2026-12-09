// SPDX-License-Identifier: Apache-2.0

package clepsydra_test

import (
	"container/heap"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/gopolis/clepsydra"
)

func mustShedder(t *testing.T, l clepsydra.Limit, opts ...clepsydra.ShedderOption) *clepsydra.Shedder {
	t.Helper()
	s, err := clepsydra.NewShedder(l, opts...)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestNewShedderValidation(t *testing.T) {
	tests := []struct {
		name  string
		limit clepsydra.Limit
		opts  []clepsydra.ShedderOption
	}{
		{"nil limit", nil, nil},
		{"zero initial", clepsydra.Fixed(0), nil},
		{"zero window", clepsydra.Fixed(1), []clepsydra.ShedderOption{clepsydra.WithWindow(0, time.Second, 1)}},
		{"max below min", clepsydra.Fixed(1), []clepsydra.ShedderOption{clepsydra.WithWindow(2*time.Second, time.Second, 1)}},
		{"zero samples", clepsydra.Fixed(1), []clepsydra.ShedderOption{clepsydra.WithWindow(time.Second, time.Second, 0)}},
		{"sheddable above default", clepsydra.Fixed(1), []clepsydra.ShedderOption{clepsydra.WithPriorityShares(0.95, 0.9)}},
		{"default above one", clepsydra.Fixed(1), []clepsydra.ShedderOption{clepsydra.WithPriorityShares(0.5, 1.1)}},
		{"zero sheddable", clepsydra.Fixed(1), []clepsydra.ShedderOption{clepsydra.WithPriorityShares(0, 0.9)}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := clepsydra.NewShedder(tt.limit, tt.opts...); err == nil {
				t.Fatal("want error")
			}
		})
	}
}

func TestShedderPriorities(t *testing.T) {
	var shed []clepsydra.ShedEvent
	s := mustShedder(t, clepsydra.Fixed(10), clepsydra.WithShedderName("api"),
		clepsydra.WithShedderHooks(&clepsydra.Hooks{OnShed: func(e clepsydra.ShedEvent) { shed = append(shed, e) }}))
	if s.Name() != "api" {
		t.Fatalf("Name() = %q, want api", s.Name())
	}
	var tokens []clepsydra.Token
	for range 8 {
		tok, ok := s.Acquire(clepsydra.PriorityDefault)
		if !ok {
			t.Fatal("default refused below 90%")
		}
		tokens = append(tokens, tok)
	}
	if _, ok := s.Acquire(clepsydra.PrioritySheddable); ok {
		t.Fatal("sheddable admitted at 80% of the limit")
	}
	for _, p := range []clepsydra.Priority{clepsydra.PriorityDefault, clepsydra.PriorityCritical} {
		tok, ok := s.Acquire(p)
		if !ok {
			t.Fatalf("priority %d refused at 80%%", p)
		}
		tokens = append(tokens, tok)
	}
	if _, ok := s.Acquire(clepsydra.PriorityCritical); ok {
		t.Fatal("critical admitted beyond the limit")
	}
	want := []clepsydra.ShedEvent{
		{Shedder: "api", Priority: clepsydra.PrioritySheddable, InFlight: 8, Limit: 10},
		{Shedder: "api", Priority: clepsydra.PriorityCritical, InFlight: 10, Limit: 10},
	}
	if len(shed) != 2 || shed[0] != want[0] || shed[1] != want[1] {
		t.Fatalf("shed events %+v", shed)
	}
	for _, tok := range tokens {
		tok.Done(clepsydra.SignalIgnored)
	}
	if s.InFlight() != 0 || s.CurrentLimit() != 10 {
		t.Fatalf("InFlight %d, CurrentLimit %d", s.InFlight(), s.CurrentLimit())
	}
}

func TestShedderAlwaysAdmitsOne(t *testing.T) {
	s := mustShedder(t, clepsydra.Fixed(1))
	tok, ok := s.Acquire(clepsydra.PrioritySheddable)
	if !ok {
		t.Fatal("a limit of 1 must admit one request of any priority")
	}
	tok.Done(clepsydra.SignalSuccess)
	if _, ok := s.Acquire(clepsydra.Priority(99)); !ok {
		t.Fatal("unknown priorities use the full limit")
	}
}

func TestZeroTokenDone(t *testing.T) {
	clepsydra.Token{}.Done(clepsydra.SignalSuccess)
	clepsydra.Admission{}.Done(clepsydra.SignalDropped)
}

type recordingLimit struct {
	next    int
	windows []clepsydra.Window
}

func (r *recordingLimit) InitialLimit() int { return 5 }

func (r *recordingLimit) Update(w clepsydra.Window) int {
	r.windows = append(r.windows, w)
	return r.next
}

func TestShedderWindowAggregation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rec := &recordingLimit{next: 0}
		var changes []clepsydra.LimitEvent
		s := mustShedder(t, rec,
			clepsydra.WithWindow(time.Second, 5*time.Second, 3),
			clepsydra.WithShedderHooks(&clepsydra.Hooks{OnLimitChange: func(e clepsydra.LimitEvent) { changes = append(changes, e) }}))

		a, _ := s.Acquire(clepsydra.PriorityDefault)
		b, _ := s.Acquire(clepsydra.PriorityDefault)
		c, _ := s.Acquire(clepsydra.PriorityDefault)
		time.Sleep(10 * time.Millisecond)
		a.Done(clepsydra.SignalSuccess)
		time.Sleep(20 * time.Millisecond)
		b.Done(clepsydra.SignalDropped)
		c.Done(clepsydra.SignalIgnored)
		time.Sleep(time.Second)
		d, _ := s.Acquire(clepsydra.PriorityDefault)
		e, _ := s.Acquire(clepsydra.PriorityDefault)
		time.Sleep(50 * time.Millisecond)
		d.Done(clepsydra.SignalSuccess)
		if len(rec.windows) != 0 {
			t.Fatal("window closed with 2 of 3 samples before max duration")
		}
		e.Done(clepsydra.SignalSuccess)
		if len(rec.windows) != 1 {
			t.Fatalf("windows = %d, want 1", len(rec.windows))
		}
		w := rec.windows[0]
		want := clepsydra.Window{
			Limit: 5, Samples: 3, Dropped: 1, MinRTT: 10 * time.Millisecond,
			AvgRTT: (10*time.Millisecond + 2*50*time.Millisecond) / 3, MaxInFlight: 3,
			Duration: 1080 * time.Millisecond,
		}
		if w != want {
			t.Fatalf("window %+v\nwant   %+v", w, want)
		}
		if s.CurrentLimit() != 1 || len(changes) != 1 || changes[0].Old != 5 || changes[0].New != 1 {
			t.Fatalf("limit %d, changes %+v (Update result is clamped to 1)", s.CurrentLimit(), changes)
		}
	})
}

func TestShedderMaxWindowClosesOnDropsAlone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rec := &recordingLimit{next: 7}
		s := mustShedder(t, rec, clepsydra.WithWindow(time.Second, 2*time.Second, 100))
		time.Sleep(2 * time.Second)
		tok, _ := s.Acquire(clepsydra.PriorityDefault)
		tok.Done(clepsydra.SignalDropped)
		if len(rec.windows) != 1 || rec.windows[0].Samples != 0 || rec.windows[0].AvgRTT != 0 || s.CurrentLimit() != 7 {
			t.Fatalf("windows %+v, limit %d", rec.windows, s.CurrentLimit())
		}
	})
}

type concurrencyCheckingLimit struct {
	clepsydra.Limit
	busy       atomic.Bool
	concurrent atomic.Bool
}

func (c *concurrencyCheckingLimit) Update(w clepsydra.Window) int {
	if !c.busy.CompareAndSwap(false, true) {
		c.concurrent.Store(true)
	}
	defer c.busy.Store(false)
	time.Sleep(time.Microsecond)
	return c.Limit.Update(w)
}

func TestShedderInvariantsUnderStress(t *testing.T) {
	before := runtime.NumGoroutine()
	limit := &concurrencyCheckingLimit{Limit: clepsydra.Fixed(16)}
	s := mustShedder(t, limit, clepsydra.WithWindow(time.Microsecond, time.Millisecond, 1))
	var over atomic.Bool
	var wg sync.WaitGroup
	for i := range 100 {
		wg.Go(func() {
			p := clepsydra.Priority(i % 3)
			for range 1000 {
				tok, ok := s.Acquire(p)
				if !ok {
					continue
				}
				if s.InFlight() > 16 {
					over.Store(true)
				}
				tok.Done(clepsydra.Signal(i % 3))
			}
		})
	}
	wg.Wait()
	if over.Load() {
		t.Error("in-flight exceeded the limit")
	}
	if limit.concurrent.Load() {
		t.Error("Limit.Update ran concurrently")
	}
	if s.InFlight() != 0 {
		t.Errorf("InFlight = %d after all tokens finished", s.InFlight())
	}
	// Finished goroutines may still be exiting after wg.Wait returns.
	after := runtime.NumGoroutine()
	for deadline := time.Now().Add(time.Second); after > before && time.Now().Before(deadline); after = runtime.NumGoroutine() {
		time.Sleep(time.Millisecond)
	}
	if after > before {
		t.Errorf("goroutines grew from %d to %d", before, after)
	}
}

type summingLimit struct {
	samples, dropped int
	badMin           bool
}

func (l *summingLimit) InitialLimit() int { return 1 << 20 }

func (l *summingLimit) Update(w clepsydra.Window) int {
	l.samples += w.Samples
	l.dropped += w.Dropped
	if w.Samples > 0 && (w.MinRTT > w.AvgRTT || w.MinRTT < 0) {
		l.badMin = true
	}
	return w.Limit
}

func TestShedderCountsEverySampleOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const goroutines, rounds = 16, 300
		l := &summingLimit{}
		s := mustShedder(t, l, clepsydra.WithWindow(time.Millisecond, 2*time.Millisecond, 1))
		var wg sync.WaitGroup
		for i := range goroutines {
			wg.Go(func() {
				for j := range rounds {
					tok, ok := s.Acquire(clepsydra.PriorityCritical)
					if !ok {
						t.Error("refused below the limit")
						return
					}
					time.Sleep(time.Duration(j%3) * time.Millisecond)
					tok.Done(clepsydra.Signal(i % 2))
				}
			})
		}
		wg.Wait()
		time.Sleep(2 * time.Millisecond)
		tok, _ := s.Acquire(clepsydra.PriorityDefault)
		tok.Done(clepsydra.SignalDropped)

		const each = goroutines / 2 * rounds
		if l.samples != each || l.dropped != each+1 {
			t.Fatalf("windows saw %d samples and %d drops, want %d and %d", l.samples, l.dropped, each, each+1)
		}
		if l.badMin {
			t.Fatal("a window reported MinRTT outside [0, AvgRTT]")
		}
	})
}

func TestShedderAllocs(t *testing.T) {
	if debugBuild {
		t.Skip("the clepsydradebug build allocates per token")
	}
	s := mustShedder(t, clepsydra.Fixed(100))
	allocs := testing.AllocsPerRun(1000, func() {
		tok, _ := s.Acquire(clepsydra.PriorityDefault)
		tok.Done(clepsydra.SignalSuccess)
	})
	if allocs != 0 {
		t.Fatalf("Acquire and Done allocate %v times, want 0", allocs)
	}
}

// pending is a request admitted by the simulated server.
type pending struct {
	tok    clepsydra.Token
	finish time.Time
}

type byFinish []pending

func (h byFinish) Len() int           { return len(h) }
func (h byFinish) Less(i, j int) bool { return h[i].finish.Before(h[j].finish) }
func (h byFinish) Swap(i, j int)      { h[i], h[j] = h[j], h[i] }
func (h *byFinish) Push(x any)        { *h = append(*h, x.(pending)) }
func (h *byFinish) Pop() any {
	old := *h
	p := old[len(old)-1]
	*h = old[:len(old)-1]
	return p
}

// server simulates C workers with a FIFO queue in front, driven by fake
// time inside a synctest bubble.
type server struct {
	shedder *clepsydra.Shedder
	workers int
	service time.Duration
	busy    int
	queue   []clepsydra.Token
	running byFinish
}

func (s *server) run(d, arrivalEvery time.Duration) {
	end := time.Now().Add(d)
	nextArrival := time.Now()
	for {
		next := nextArrival
		if len(s.running) > 0 && s.running[0].finish.Before(next) {
			next = s.running[0].finish
		}
		if next.After(end) {
			time.Sleep(time.Until(end))
			return
		}
		time.Sleep(time.Until(next))
		if len(s.running) > 0 && !s.running[0].finish.After(next) {
			p := heap.Pop(&s.running).(pending)
			p.tok.Done(clepsydra.SignalSuccess)
			s.busy--
		} else {
			nextArrival = nextArrival.Add(arrivalEvery)
			if tok, ok := s.shedder.Acquire(clepsydra.PriorityDefault); ok {
				s.queue = append(s.queue, tok)
			}
		}
		for s.busy < s.workers && len(s.queue) > 0 {
			heap.Push(&s.running, pending{tok: s.queue[0], finish: time.Now().Add(s.service)})
			s.queue = s.queue[1:]
			s.busy++
		}
	}
}

func TestGradient2Convergence(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const workers = 30
		g2, err := clepsydra.Gradient2(clepsydra.Gradient2Config{Initial: 20, Min: 5, Max: 200, Tolerance: 1})
		if err != nil {
			t.Fatal(err)
		}
		windows := 0
		s := mustShedder(t, g2,
			clepsydra.WithWindow(100*time.Millisecond, 500*time.Millisecond, 10),
			clepsydra.WithShedderHooks(&clepsydra.Hooks{OnLimitChange: func(clepsydra.LimitEvent) { windows++ }}))
		srv := &server{shedder: s, workers: workers, service: 10 * time.Millisecond}

		srv.run(3*time.Second, 150*time.Microsecond)
		settled := s.CurrentLimit()
		if windows > 32 || settled < workers*3/4 || settled > workers*5/4 {
			t.Fatalf("after %d windows the limit is %d, want within 25%% of %d", windows, settled, workers)
		}

		srv.service *= 3
		srv.run(2*time.Second, 150*time.Microsecond)
		slowed := s.CurrentLimit()
		if slowed < workers*3/4 || slowed > workers*2 {
			t.Fatalf("limit %d when service time tripled, want it to stay near the %d workers", slowed, workers)
		}

		srv.service /= 3
		srv.run(10*time.Second, 150*time.Microsecond)
		if recovered := s.CurrentLimit(); recovered < workers*3/4 || recovered > workers*2 {
			t.Fatalf("limit %d after recovery, want it near the %d workers", recovered, workers)
		}
		t.Logf("settled %d, slowed %d, recovered %d", settled, slowed, s.CurrentLimit())
	})
}

func BenchmarkShedderAcquireDone(b *testing.B) {
	s, err := clepsydra.NewShedder(clepsydra.Fixed(1 << 20))
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	for b.Loop() {
		tok, _ := s.Acquire(clepsydra.PriorityDefault)
		tok.Done(clepsydra.SignalSuccess)
	}
}

func BenchmarkShedderParallel(b *testing.B) {
	s, err := clepsydra.NewShedder(clepsydra.Fixed(1 << 20))
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			tok, _ := s.Acquire(clepsydra.PriorityDefault)
			tok.Done(clepsydra.SignalSuccess)
		}
	})
}
