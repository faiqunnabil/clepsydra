// SPDX-License-Identifier: Apache-2.0

package clepsydra

import "context"

// Gate combines an optional Shedder with per-key rate limit rules into one
// admission decision. It is safe for concurrent use.
//
// The shedder runs first: it is a cheap local check, while rules may call
// a remote store, so an overloaded server stops work before adding load to
// Redis.
type Gate struct {
	shedder *Shedder
	refund  bool
	hooks   *Hooks
}

type gateConfig struct {
	shedder *Shedder
	refund  bool
	hooks   *Hooks
}

// GateOption configures a Gate.
type GateOption func(*gateConfig)

// WithShedder adds load shedding. Without a shedder the Gate only applies
// rate limit rules.
func WithShedder(s *Shedder) GateOption { return func(c *gateConfig) { c.shedder = s } }

// WithRefundOnDeny returns units consumed by earlier rules when a later
// rule denies the request, so a rejected request does not use up quota.
// It needs stores that implement Refunder. Default true.
func WithRefundOnDeny(enabled bool) GateOption { return func(c *gateConfig) { c.refund = enabled } }

// WithGateHooks sets callbacks for decisions the Gate makes itself:
// OnDecision fires with an empty Rule when the shedder rejects a request.
// Rule decisions are reported by each Limiter's own hooks.
func WithGateHooks(h *Hooks) GateOption { return func(c *gateConfig) { c.hooks = h } }

// NewGate returns a Gate.
func NewGate(opts ...GateOption) (*Gate, error) {
	cfg := gateConfig{refund: true}
	for _, opt := range opts {
		opt(&cfg)
	}
	return &Gate{shedder: cfg.shedder, refund: cfg.refund, hooks: cfg.hooks}, nil
}

// Check is one rate limit rule evaluated for a request.
type Check struct {
	Limiter *Limiter
	Key     string
	// Cost is the number of units the request consumes; 0 means 1.
	Cost int64
	// Quota overrides the limiter's quota for this request when not nil.
	Quota *Quota
}

// Admission is a slot granted by Gate.Admit. When the Decision is OK it
// must be finished exactly once with Done. The zero Admission is valid
// and Done on it does nothing.
type Admission struct {
	token Token
}

// Done reports how the request finished, releasing its shedder slot.
func (a Admission) Done(sig Signal) { a.token.Done(sig) }

// Admit decides whether a request of priority p may proceed. It never
// blocks except while waiting for a store, which the limiters bound with
// their timeouts.
//
// A request is admitted when the shedder grants a slot and every check
// allows it. The returned Decision is the denying one, or for an admitted
// request the strictest rule (lowest Remaining/Limit), which is what
// protocol headers should report. Checks with a nil Limiter are skipped.
func (g *Gate) Admit(ctx context.Context, p Priority, checks ...Check) (Admission, Decision) {
	var token Token
	if g.shedder != nil {
		t, ok := g.shedder.Acquire(p)
		if !ok {
			d := Decision{Outcome: OutcomeOverloaded}
			if h := g.hooks; h != nil && h.OnDecision != nil {
				h.OnDecision(ctx, DecisionEvent{Outcome: OutcomeOverloaded, Cost: 1})
			}
			return Admission{}, d
		}
		token = t
	}

	result := Decision{Outcome: OutcomeAllowed}
	strictest := -1
	var degraded uint64
	for i, c := range checks {
		if c.Limiter == nil {
			continue
		}
		d := g.check(ctx, c)
		if !d.OK() {
			if g.refund {
				g.refundBefore(ctx, checks[:i], degraded)
			}
			token.Done(SignalIgnored)
			return Admission{}, d
		}
		if d.Degraded && i < 64 {
			degraded |= 1 << i
		}
		if strictest < 0 || stricter(d, result) {
			result, strictest = d, i
		}
	}
	return Admission{token: token}, result
}

func (g *Gate) check(ctx context.Context, c Check) Decision {
	q := c.Limiter.Quota()
	if c.Quota != nil {
		q = *c.Quota
	}
	d, _ := c.Limiter.AllowQuota(ctx, c.Key, q, cost(c))
	return d
}

// refundBefore returns the units consumed by checks that already allowed
// the request. Degraded decisions never reached the store, so they are
// not refunded; degraded holds one bit per check index.
func (g *Gate) refundBefore(ctx context.Context, checks []Check, degraded uint64) {
	for i, c := range checks {
		if c.Limiter == nil || i < 64 && degraded&(1<<i) != 0 {
			continue
		}
		q := c.Limiter.Quota()
		if c.Quota != nil {
			q = *c.Quota
		}
		c.Limiter.refund(ctx, c.Key, q, cost(c))
	}
}

func cost(c Check) int64 {
	if c.Cost == 0 {
		return 1
	}
	return c.Cost
}

// stricter reports whether a leaves a smaller share of its quota than b.
func stricter(a, b Decision) bool {
	return float64(a.Remaining)*float64(b.Limit) < float64(b.Remaining)*float64(a.Limit)
}
