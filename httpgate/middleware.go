// SPDX-License-Identifier: Apache-2.0

// Package httpgate applies a clepsydra.Gate to net/http handlers.
//
// The middleware sheds load and enforces rate limit rules before the
// handler runs, answers rejected requests with 429 or 503, Retry-After and
// an RFC 9457 problem body, and writes the IETF RateLimit headers on every
// limited response. It works with any router built on http.Handler.
package httpgate

import (
	"encoding/json"
	"math/rand/v2"
	"net/http"
	"strconv"
	"time"

	"github.com/faiqunnabil/clepsydra"
)

// KeyFunc extracts a rate limit key from a request. ok false skips the
// rule for this request.
type KeyFunc func(r *http.Request) (key string, ok bool)

// Rule is one rate limit applied by the middleware.
type Rule struct {
	Limiter *clepsydra.Limiter
	Key     KeyFunc
	// Cost returns the units a request consumes. nil means 1.
	Cost func(r *http.Request) int64
	// Quota returns a per-request quota, for example by plan. nil, or ok
	// false, uses the limiter's quota.
	Quota func(r *http.Request, key string) (q clepsydra.Quota, ok bool)
}

// Option configures the middleware.
type Option func(*config)

type config struct {
	rules       []Rule
	priority    func(r *http.Request) clepsydra.Priority
	exempt      func(r *http.Request) bool
	classify    func(r *http.Request, status int, panicked bool) clepsydra.Signal
	denied      func(w http.ResponseWriter, r *http.Request, d clepsydra.Decision)
	format      HeaderFormat
	retryBase   time.Duration
	retryJitter time.Duration
}

// WithRules sets the rate limit rules, evaluated in order.
func WithRules(rules ...Rule) Option { return func(c *config) { c.rules = rules } }

// WithPriority sets how a request's shedding priority is chosen. Default
// clepsydra.PriorityDefault for every request.
func WithPriority(f func(r *http.Request) clepsydra.Priority) Option {
	return func(c *config) { c.priority = f }
}

// WithExempt skips admission control entirely for requests f accepts,
// such as health checks.
func WithExempt(f func(r *http.Request) bool) Option { return func(c *config) { c.exempt = f } }

// WithClassifier sets how a finished request is reported to the shedder.
// The default is DefaultClassifier.
func WithClassifier(f func(r *http.Request, status int, panicked bool) clepsydra.Signal) Option {
	return func(c *config) { c.classify = f }
}

// WithDeniedHandler replaces the problem body written for rejected
// requests. Status-independent headers (RateLimit and Retry-After) are
// already set when f runs; f writes the status and body.
func WithDeniedHandler(f func(w http.ResponseWriter, r *http.Request, d clepsydra.Decision)) Option {
	return func(c *config) { c.denied = f }
}

// WithHeaderFormat selects the rate limit headers. Default HeaderIETF.
func WithHeaderFormat(f HeaderFormat) Option { return func(c *config) { c.format = f } }

// WithOverloadRetryAfter sets Retry-After for shed requests to base plus a
// random duration below jitter, so rejected clients do not retry in
// lockstep. Default 1s and 1s.
func WithOverloadRetryAfter(base, jitter time.Duration) Option {
	return func(c *config) { c.retryBase, c.retryJitter = base, jitter }
}

// DefaultClassifier reports a panic or a 503 or 504 response as
// clepsydra.SignalDropped, a request whose client went away as
// clepsydra.SignalIgnored, and anything else as clepsydra.SignalSuccess.
func DefaultClassifier(r *http.Request, status int, panicked bool) clepsydra.Signal {
	switch {
	case panicked || status == http.StatusServiceUnavailable || status == http.StatusGatewayTimeout:
		return clepsydra.SignalDropped
	case r.Context().Err() != nil:
		return clepsydra.SignalIgnored
	default:
		return clepsydra.SignalSuccess
	}
}

// maxStackRules is how many rules are evaluated without allocating.
const maxStackRules = 8

// Middleware returns middleware that admits requests through g.
func Middleware(g *clepsydra.Gate, opts ...Option) func(http.Handler) http.Handler {
	cfg := config{classify: DefaultClassifier, retryBase: time.Second, retryJitter: time.Second}
	for _, opt := range opts {
		opt(&cfg)
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			cfg.serve(g, next, w, r)
		})
	}
}

func (c *config) serve(g *clepsydra.Gate, next http.Handler, w http.ResponseWriter, r *http.Request) {
	if c.exempt != nil && c.exempt(r) {
		next.ServeHTTP(w, r)
		return
	}
	p := clepsydra.PriorityDefault
	if c.priority != nil {
		p = c.priority(r)
	}

	var checkBuf [maxStackRules]clepsydra.Check
	var quotaBuf [maxStackRules]clepsydra.Quota
	checks, quotas := checkBuf[:0], quotaBuf[:]
	if len(c.rules) > maxStackRules {
		checks = make([]clepsydra.Check, 0, len(c.rules))
		quotas = make([]clepsydra.Quota, len(c.rules))
	}
	for _, rule := range c.rules {
		key, ok := rule.Key(r)
		if !ok {
			continue
		}
		q := rule.Limiter.Quota()
		check := clepsydra.Check{Limiter: rule.Limiter, Key: key}
		if rule.Quota != nil {
			if override, ok := rule.Quota(r, key); ok {
				q, check.Quota = override, &override
			}
		}
		if rule.Cost != nil {
			check.Cost = rule.Cost(r)
		}
		quotas[len(checks)] = q
		checks = append(checks, check)
	}

	adm, d := g.Admit(r.Context(), p, checks...)
	if !d.OK() {
		c.reject(w, r, d, checks, quotas)
		return
	}
	if len(checks) > 0 {
		c.writeRateLimit(w.Header(), d, checks, quotas)
	}

	rw := &responseWriter{ResponseWriter: w}
	completed := false
	defer func() { adm.Done(c.classify(r, rw.statusCode(), !completed)) }()
	next.ServeHTTP(rw, r)
	completed = true
}

// writeRateLimit writes the headers for checks, whose quotas are at the
// same index in quotas.
func (c *config) writeRateLimit(h http.Header, d clepsydra.Decision, checks []clepsydra.Check, quotas []clepsydra.Quota) {
	if c.format == HeaderNone {
		return
	}
	var buf [512]byte
	b := buf[:0]
	for i, check := range checks {
		if i > 0 {
			b = append(b, ", "...)
		}
		q := quotas[i]
		b = appendPolicy(b, check.Limiter.Name(), q.Burst, time.Duration(q.Burst)*q.EmissionInterval())
	}
	writeHeaders(h, b, d.Rule, d, c.format)
}

const (
	problemQuota    = "https://iana.org/assignments/http-problem-types#quota-exceeded"
	problemCapacity = "https://iana.org/assignments/http-problem-types#temporary-reduced-capacity"
)

type problem struct {
	Type             string   `json:"type"`
	Title            string   `json:"title"`
	Status           int      `json:"status"`
	ViolatedPolicies []string `json:"violated-policies,omitempty"`
}

func (c *config) reject(w http.ResponseWriter, r *http.Request, d clepsydra.Decision, checks []clepsydra.Check, quotas []clepsydra.Quota) {
	h := w.Header()
	var body problem
	switch d.Outcome {
	case clepsydra.OutcomeRateLimited:
		c.writeRateLimit(h, d, checks, quotas)
		h.Set(headerRetryAfter, strconv.FormatInt(retryAfterSeconds(d.RetryAfter), 10))
		body = problem{
			Type:             problemQuota,
			Title:            "Request cannot be satisfied as assigned quota has been exceeded",
			Status:           http.StatusTooManyRequests,
			ViolatedPolicies: []string{d.Rule},
		}
	case clepsydra.OutcomeOverloaded:
		h.Set(headerRetryAfter, strconv.FormatInt(retryAfterSeconds(c.overloadRetryAfter()), 10))
		body = problem{Type: problemCapacity, Title: "Service is temporarily overloaded", Status: http.StatusServiceUnavailable}
	default:
		h.Set(headerRetryAfter, strconv.FormatInt(retryAfterSeconds(d.RetryAfter), 10))
		body = problem{Type: problemCapacity, Title: "Rate limit store is unavailable", Status: http.StatusServiceUnavailable}
	}
	if c.denied != nil {
		c.denied(w, r, d)
		return
	}
	h.Set("Content-Type", "application/problem+json")
	h.Set("Cache-Control", "no-store")
	w.WriteHeader(body.Status)
	_ = json.NewEncoder(w).Encode(body)
}

func (c *config) overloadRetryAfter() time.Duration {
	if c.retryJitter <= 0 {
		return c.retryBase
	}
	return c.retryBase + rand.N(c.retryJitter) //nolint:gosec // jitter only spreads retries, it needs no unpredictability
}
