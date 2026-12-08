// SPDX-License-Identifier: Apache-2.0

package clepsydra

import (
	"errors"
	"math"
	"math/bits"
	"runtime"
	"sync"
	"sync/atomic"
	"time"
)

// Shedder keeps the number of in-flight requests under an adaptive
// concurrency limit and rejects the rest, lowest priority first. It never
// blocks and starts no goroutines. It is safe for concurrent use.
type Shedder struct {
	limit      Limit
	name       string
	hooks      *Hooks
	shares     [3]float64
	minWindow  int64
	maxWindow  int64
	minSamples int
	base       time.Time
	win        *windowShards

	current     atomic.Int64
	maxInflight atomic.Int64
	winStart    atomic.Int64

	_        cacheLinePad
	inflight atomic.Int64
	_        cacheLinePad

	mu sync.Mutex
}

type cacheLinePad [128]byte

// windowShards is held by pointer so that Shedder stays comparable.
type windowShards struct {
	shards []windowShard
	mask   int64
}

// windowShard holds the open window's samples from a subset of Done calls,
// so concurrent calls rarely write the same cache line.
type windowShard struct {
	minRTT  atomic.Int64
	sumRTT  atomic.Int64
	samples atomic.Int64
	dropped atomic.Int64
	_       [96]byte
}

type shedderConfig struct {
	minWindow, maxWindow time.Duration
	minSamples           int
	sheddable, def       float64
	hooks                *Hooks
	name                 string
}

// ShedderOption configures a Shedder.
type ShedderOption func(*shedderConfig)

// WithWindow sets how samples are aggregated. A window closes once it is
// at least minDuration old with minSamples successful samples, or at least
// maxDuration old with any sample or drop. Defaults 1s, 5s and 10.
func WithWindow(minDuration, maxDuration time.Duration, minSamples int) ShedderOption {
	return func(c *shedderConfig) {
		c.minWindow, c.maxWindow, c.minSamples = minDuration, maxDuration, minSamples
	}
}

// WithPriorityShares sets the fraction of the limit that PrioritySheddable
// and PriorityDefault requests may occupy. PriorityCritical may use the
// whole limit. Defaults 0.75 and 0.9.
func WithPriorityShares(sheddable, def float64) ShedderOption {
	return func(c *shedderConfig) { c.sheddable, c.def = sheddable, def }
}

// WithShedderHooks sets observability callbacks for rejections and limit
// changes.
func WithShedderHooks(h *Hooks) ShedderOption {
	return func(c *shedderConfig) { c.hooks = h }
}

// WithShedderName names the shedder in hook events. Default "default".
func WithShedderName(name string) ShedderOption {
	return func(c *shedderConfig) { c.name = name }
}

// NewShedder returns a Shedder driven by limit. A Limit holds state and
// must not be shared between shedders.
func NewShedder(limit Limit, opts ...ShedderOption) (*Shedder, error) {
	if limit == nil {
		return nil, errors.New("clepsydra: shedder limit must not be nil")
	}
	cfg := shedderConfig{
		minWindow: time.Second, maxWindow: 5 * time.Second, minSamples: 10,
		sheddable: 0.75, def: 0.9, name: "default",
	}
	for _, opt := range opts {
		opt(&cfg)
	}
	switch {
	case cfg.minWindow <= 0 || cfg.maxWindow < cfg.minWindow:
		return nil, errors.New("clepsydra: shedder window needs 0 < min <= max")
	case cfg.minSamples < 1:
		return nil, errors.New("clepsydra: shedder window needs at least one sample")
	case !(cfg.sheddable > 0 && cfg.sheddable <= cfg.def && cfg.def <= 1):
		return nil, errors.New("clepsydra: priority shares need 0 < sheddable <= default <= 1")
	}
	initial := limit.InitialLimit()
	if initial < 1 {
		return nil, errors.New("clepsydra: initial limit must be at least 1")
	}
	s := &Shedder{
		limit:      limit,
		name:       cfg.name,
		hooks:      cfg.hooks,
		minWindow:  int64(cfg.minWindow),
		maxWindow:  int64(cfg.maxWindow),
		minSamples: cfg.minSamples,
		base:       time.Now(),
	}
	n := 1 << bits.Len(uint(min(runtime.GOMAXPROCS(0), 64)-1))
	s.win = &windowShards{shards: make([]windowShard, n), mask: int64(n - 1)}
	for i := range s.win.shards {
		s.win.shards[i].minRTT.Store(math.MaxInt64)
	}
	s.shares[PriorityDefault] = cfg.def
	s.shares[PriorityCritical] = 1
	s.shares[PrioritySheddable] = cfg.sheddable
	s.current.Store(int64(initial))
	return s, nil
}

// Name returns the name set with WithShedderName.
func (s *Shedder) Name() string { return s.name }

// CurrentLimit returns the current concurrency limit.
func (s *Shedder) CurrentLimit() int { return int(s.current.Load()) }

// InFlight returns the number of slots currently held.
func (s *Shedder) InFlight() int { return int(s.inflight.Load()) }

// Acquire takes a slot for a request of priority p. It never blocks. When
// ok is true the Token must be finished exactly once with Token.Done.
func (s *Shedder) Acquire(p Priority) (t Token, ok bool) {
	share := 1.0
	if int(p) < len(s.shares) {
		share = s.shares[p]
	}
	limit := s.current.Load()
	threshold := max(1, int64(float64(limit)*share))
	for {
		cur := s.inflight.Load()
		if cur >= threshold {
			if h := s.hooks; h != nil && h.OnShed != nil {
				h.OnShed(ShedEvent{Shedder: s.name, Priority: p, InFlight: int(cur), Limit: int(limit)})
			}
			return Token{}, false
		}
		if s.inflight.CompareAndSwap(cur, cur+1) {
			s.raiseMaxInflight(cur + 1)
			return newToken(s, s.now()), true
		}
	}
}

func (s *Shedder) raiseMaxInflight(n int64) {
	for {
		m := s.maxInflight.Load()
		if n <= m || s.maxInflight.CompareAndSwap(m, n) {
			return
		}
	}
}

func (s *Shedder) now() int64 { return int64(time.Since(s.base)) }

func (s *Shedder) done(start int64, sig Signal) {
	// Concurrent calls see distinct counts, which spreads them over shards.
	sh := &s.win.shards[s.inflight.Add(-1)&s.win.mask]
	now := s.now()
	switch sig {
	case SignalSuccess:
		rtt := max(now-start, 0)
		for m := sh.minRTT.Load(); rtt < m && !sh.minRTT.CompareAndSwap(m, rtt); m = sh.minRTT.Load() {
		}
		sh.sumRTT.Add(rtt)
		sh.samples.Add(1)
	case SignalDropped:
		sh.dropped.Add(1)
	}
	if now-s.winStart.Load() >= s.minWindow {
		s.maybeCloseWindow(now)
	}
}

// maybeCloseWindow holds s.mu, so Limit.Update is never concurrent.
func (s *Shedder) maybeCloseWindow(now int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	elapsed := now - s.winStart.Load()
	var samples, dropped int64
	for i := range s.win.shards {
		samples += s.win.shards[i].samples.Load()
		dropped += s.win.shards[i].dropped.Load()
	}
	if elapsed >= s.minWindow && samples >= int64(s.minSamples) ||
		elapsed >= s.maxWindow && samples+dropped >= 1 {
		s.closeWindow(now, elapsed)
	}
}

func (s *Shedder) closeWindow(now, elapsed int64) {
	// Samples are swapped before the sums and minimums they were added after,
	// so every counted sample's RTT is in the window.
	var samples, sum, dropped int64
	minRTT := int64(math.MaxInt64)
	for i := range s.win.shards {
		sh := &s.win.shards[i]
		samples += sh.samples.Swap(0)
		dropped += sh.dropped.Swap(0)
		sum += sh.sumRTT.Swap(0)
		minRTT = min(minRTT, sh.minRTT.Swap(math.MaxInt64))
	}
	s.winStart.Store(now)

	old := int(s.current.Load())
	w := Window{
		Limit:       old,
		Samples:     int(samples),
		Dropped:     int(dropped),
		MaxInFlight: int(s.maxInflight.Swap(s.inflight.Load())),
		Duration:    time.Duration(elapsed),
	}
	if samples > 0 {
		avg := sum / samples
		w.AvgRTT = time.Duration(avg)
		w.MinRTT = time.Duration(min(minRTT, avg))
	}

	next := max(1, s.limit.Update(w))
	s.current.Store(int64(next))
	if h := s.hooks; h != nil && h.OnLimitChange != nil {
		h.OnLimitChange(LimitEvent{Shedder: s.name, Old: old, New: next, Window: w})
	}
}

// Token represents one slot of a Shedder. It must be finished exactly
// once. The zero Token is valid and Done on it does nothing.
type Token struct {
	dbg   tokenDebug
	s     *Shedder
	start int64
}

func newToken(s *Shedder, start int64) Token {
	return Token{dbg: newTokenDebug(), s: s, start: start}
}

// Done releases the slot. SignalSuccess records the request's round-trip
// time as a latency sample, SignalDropped records an overload symptom and
// SignalIgnored records nothing.
func (t Token) Done(sig Signal) {
	if t.s == nil {
		return
	}
	t.dbg.markDone()
	t.s.done(t.start, sig)
}
