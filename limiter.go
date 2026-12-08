// SPDX-License-Identifier: Apache-2.0

package clepsydra

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"
)

const warnEvery = 10 * time.Second

// Limiter enforces a per-key Quota using a Store. It is safe for
// concurrent use.
type Limiter struct {
	name    string
	store   Store
	quota   atomic.Pointer[Quota]
	cfg     limiterConfig
	timeout time.Duration
	breaker *breaker
	deny    *denyCache

	base     time.Time
	lastWarn atomic.Int64
}

// NewLimiter returns a Limiter named name that stores state in store and
// enforces q by default. The name identifies the rule in headers, metrics
// and store keys.
func NewLimiter(name string, store Store, q Quota, opts ...LimiterOption) (*Limiter, error) {
	if name == "" {
		return nil, errors.New("clepsydra: limiter name must not be empty")
	}
	if store == nil {
		return nil, errors.New("clepsydra: limiter store must not be nil")
	}
	if err := q.Validate(); err != nil {
		return nil, err
	}
	cfg := limiterConfig{failPolicy: FailOpen(), storeTimeout: defaultStoreTimeout}
	for _, opt := range opts {
		opt(&cfg)
	}
	if err := cfg.failPolicy.validate(); err != nil {
		return nil, err
	}
	if cfg.storeTimeout < 0 {
		return nil, errors.New("clepsydra: store timeout must not be negative")
	}
	if cfg.denyCacheKeys < 0 {
		return nil, errors.New("clepsydra: deny cache size must not be negative")
	}

	l := &Limiter{name: name, store: store, cfg: cfg, timeout: cfg.storeTimeout, base: time.Now()}
	l.quota.Store(&q)
	l.lastWarn.Store(-int64(warnEvery))
	if _, ok := store.(interface{ NonBlocking() }); ok {
		l.timeout = 0
	}
	if cfg.breaker != nil {
		l.breaker = newBreaker(*cfg.breaker, l.breakerChanged)
	}
	if cfg.denyCacheKeys > 0 {
		l.deny = newDenyCache(cfg.denyCacheKeys)
	}
	return l, nil
}

// Name returns the limiter's name.
func (l *Limiter) Name() string { return l.name }

// Quota returns the limiter's current default quota.
func (l *Limiter) Quota() Quota { return *l.quota.Load() }

// SetQuota atomically replaces the default quota. Stored state stays
// valid and the new quota applies from the next decision.
func (l *Limiter) SetQuota(q Quota) error {
	if err := q.Validate(); err != nil {
		return err
	}
	l.quota.Store(&q)
	return nil
}

// Allow is AllowN(ctx, key, 1).
func (l *Limiter) Allow(ctx context.Context, key string) (Decision, error) {
	return l.AllowQuota(ctx, key, *l.quota.Load(), 1)
}

// AllowN consumes n units for key under the default quota.
func (l *Limiter) AllowN(ctx context.Context, key string, n int64) (Decision, error) {
	return l.AllowQuota(ctx, key, *l.quota.Load(), n)
}

// Peek reports the state of key without consuming anything.
func (l *Limiter) Peek(ctx context.Context, key string) (Decision, error) {
	return l.AllowQuota(ctx, key, *l.quota.Load(), 0)
}

// AllowQuota consumes n units for key under q instead of the default
// quota, for example to apply a per-tenant tier.
//
// The returned Decision is always usable. A non-nil error means q is
// invalid (ErrInvalidQuota), n exceeds q.Burst (ErrCostExceedsBurst), or
// the store failed and the fail policy decided (Decision.Degraded is
// true). Callers may ignore the error and act on the Decision alone.
func (l *Limiter) AllowQuota(ctx context.Context, key string, q Quota, n int64) (Decision, error) {
	d, cached, err := l.decide(ctx, key, q, n)
	if h := l.cfg.hooks; h != nil && h.OnDecision != nil {
		h.OnDecision(ctx, DecisionEvent{Rule: l.name, Outcome: d.Outcome, Degraded: d.Degraded, Cost: n, DenyCached: cached})
	}
	return d, err
}

// Reset deletes the state of key. It returns ErrNotSupported when the
// store does not implement Resetter.
func (l *Limiter) Reset(ctx context.Context, key string) error {
	if l.deny != nil {
		l.deny.remove(key)
	}
	rs, ok := l.store.(Resetter)
	if !ok {
		return ErrNotSupported
	}
	return l.withKey(key, func(k string) error { return rs.Reset(ctx, k) })
}

// refund returns n units of q to key. Errors are ignored: a lost refund
// only makes the limiter slightly stricter.
func (l *Limiter) refund(ctx context.Context, key string, q Quota, n int64) {
	rf, ok := l.store.(Refunder)
	if !ok || n <= 0 {
		return
	}
	if l.timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, l.timeout)
		defer cancel()
	}
	_ = l.withKey(key, func(k string) error { return rf.Refund(ctx, k, q, n) })
}

func (l *Limiter) decide(ctx context.Context, key string, q Quota, n int64) (d Decision, denyCached bool, err error) {
	if err := q.Validate(); err != nil {
		return l.denied(q, 0), false, err
	}
	if n < 0 {
		return l.denied(q, 0), false, fmt.Errorf("%w: negative cost %d", ErrInvalidQuota, n)
	}
	if n > q.Burst {
		return l.denied(q, 0), false, ErrCostExceedsBurst
	}
	if l.deny != nil && n > 0 {
		if wait := l.deny.lookup(key); wait > 0 {
			return l.denied(q, wait), true, nil
		}
	}
	if l.breaker != nil && !l.breaker.allow() {
		d, err = l.fail(ctx, key, q, n, ErrBreakerOpen)
		return d, false, err
	}

	r, err := l.take(ctx, key, q, n)
	if err != nil {
		d, err = l.fail(ctx, key, q, n, err)
		return d, false, err
	}
	if !r.Allowed && l.deny != nil && n > 0 {
		l.deny.add(key, r.RetryAfter)
	}
	return l.fromResult(q, r), false, nil
}

func (l *Limiter) take(ctx context.Context, key string, q Quota, n int64) (Result, error) {
	callCtx := ctx
	if l.timeout > 0 {
		var cancel context.CancelFunc
		callCtx, cancel = context.WithTimeoutCause(ctx, l.timeout, ErrStoreTimeout)
		defer cancel()
	}
	hooks := l.cfg.hooks
	timed := hooks != nil && hooks.OnStoreCall != nil
	var start time.Time
	if timed {
		start = time.Now()
	}

	var r Result
	err := l.withKey(key, func(k string) error {
		var err error
		r, err = l.store.Take(callCtx, k, q, n)
		return err
	})

	if err != nil && ctx.Err() == nil && errors.Is(context.Cause(callCtx), ErrStoreTimeout) {
		err = fmt.Errorf("%w: %w", ErrStoreTimeout, err)
	}
	if timed {
		hooks.OnStoreCall(StoreEvent{Rule: l.name, Duration: time.Since(start), Err: err})
	}
	if l.breaker != nil {
		switch {
		case err == nil:
			l.breaker.success()
		case ctx.Err() != nil:
			l.breaker.abandon()
		default:
			l.breaker.failure()
		}
	}
	return r, err
}

var keyBufPool = sync.Pool{New: func() any {
	b := make([]byte, 0, 128)
	return &b
}}

// withKey calls fn with "name:key" built in a pooled buffer, avoiding an
// allocation per call. Store implementations must not retain the key.
func (l *Limiter) withKey(key string, fn func(k string) error) error {
	bp := keyBufPool.Get().(*[]byte) //nolint:errcheck // the pool only holds *[]byte
	b := (*bp)[:0]
	b = append(b, l.name...)
	b = append(b, ':')
	b = append(b, key...)
	err := fn(unsafe.String(unsafe.SliceData(b), len(b))) //nolint:gosec // the view never outlives fn; stores must not retain keys
	if cap(b) <= 64<<10 {
		*bp = b
		keyBufPool.Put(bp)
	}
	return err
}

func (l *Limiter) fail(ctx context.Context, key string, q Quota, n int64, cause error) (Decision, error) {
	err := fmt.Errorf("clepsydra: limiter %q: %w", l.name, cause)
	l.warn("store unavailable, applying fail policy", cause)

	var d Decision
	switch l.cfg.failPolicy.mode {
	case failClosed:
		d = Decision{
			Outcome:    OutcomeStoreUnavailable,
			Rule:       l.name,
			Limit:      q.Burst,
			Window:     window(q),
			RetryAfter: time.Second,
		}
	case failLocal:
		fallback := scaleQuota(q, l.cfg.failPolicy.scale)
		var r Result
		ferr := l.withKey(key, func(k string) error {
			var e error
			r, e = l.cfg.failPolicy.fallback.Take(ctx, k, fallback, min(n, fallback.Burst))
			return e
		})
		if ferr == nil {
			d = l.fromResult(fallback, r)
			break
		}
		d = l.allowedBlind(q, n)
	default:
		d = l.allowedBlind(q, n)
	}
	d.Degraded = true
	return d, err
}

func (l *Limiter) allowedBlind(q Quota, n int64) Decision {
	return Decision{
		Outcome:   OutcomeAllowed,
		Rule:      l.name,
		Limit:     q.Burst,
		Window:    window(q),
		Remaining: q.Burst - n,
		NextUnit:  q.EmissionInterval(),
	}
}

func (l *Limiter) denied(q Quota, retryAfter time.Duration) Decision {
	return Decision{
		Outcome:    OutcomeRateLimited,
		Rule:       l.name,
		Limit:      q.Burst,
		Window:     window(q),
		RetryAfter: retryAfter,
		ResetAfter: retryAfter,
		NextUnit:   min(retryAfter, q.EmissionInterval()),
	}
}

func (l *Limiter) fromResult(q Quota, r Result) Decision {
	t := q.EmissionInterval()
	remaining := min(max(r.Remaining, 0), q.Burst)
	next := r.ResetAfter - t*time.Duration(q.Burst-remaining-1)
	d := Decision{
		Outcome:    OutcomeAllowed,
		Rule:       l.name,
		Limit:      q.Burst,
		Window:     window(q),
		Remaining:  remaining,
		ResetAfter: max(r.ResetAfter, 0),
		NextUnit:   min(max(next, 0), t),
	}
	if !r.Allowed {
		d.Outcome = OutcomeRateLimited
		d.RetryAfter = max(r.RetryAfter, 0)
	}
	return d
}

func window(q Quota) time.Duration {
	return time.Duration(q.Burst) * q.EmissionInterval()
}

func (l *Limiter) breakerChanged(from, to breakerState) {
	if h := l.cfg.hooks; h != nil && h.OnBreakerState != nil {
		h.OnBreakerState(BreakerEvent{Rule: l.name, From: from.String(), To: to.String()})
	}
	if l.cfg.logger != nil {
		l.cfg.logger.Warn("clepsydra: store circuit breaker changed state",
			slog.String("rule", l.name), slog.String("from", from.String()), slog.String("to", to.String()))
	}
}

func (l *Limiter) warn(msg string, err error) {
	if l.cfg.logger == nil {
		return
	}
	now := int64(time.Since(l.base))
	last := l.lastWarn.Load()
	if now-last < int64(warnEvery) || !l.lastWarn.CompareAndSwap(last, now) {
		return
	}
	l.cfg.logger.Warn("clepsydra: "+msg, slog.String("rule", l.name), slog.Any("error", err))
}
