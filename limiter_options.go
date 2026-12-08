// SPDX-License-Identifier: Apache-2.0

package clepsydra

import (
	"log/slog"
	"time"
)

const defaultStoreTimeout = 50 * time.Millisecond

type limiterConfig struct {
	failPolicy    FailPolicy
	storeTimeout  time.Duration
	breaker       *BreakerConfig
	denyCacheKeys int
	hooks         *Hooks
	logger        *slog.Logger
}

// LimiterOption configures a Limiter.
type LimiterOption func(*limiterConfig)

// WithFailPolicy sets what happens when the store fails. Default FailOpen.
func WithFailPolicy(p FailPolicy) LimiterOption {
	return func(c *limiterConfig) { c.failPolicy = p }
}

// WithStoreTimeout bounds each store call. Default 50ms; 0 relies on the
// caller's context alone. Stores that never wait on I/O, such as
// memstore, are not wrapped in a timeout.
func WithStoreTimeout(d time.Duration) LimiterOption {
	return func(c *limiterConfig) { c.storeTimeout = d }
}

// WithBreaker enables a circuit breaker around the store. Zero fields in
// cfg take their defaults.
func WithBreaker(cfg BreakerConfig) LimiterOption {
	return func(c *limiterConfig) { c.breaker = &cfg }
}

// WithDenyCache remembers up to maxKeys denied keys locally until their
// RetryAfter elapses, so repeated requests skip the store. 0 disables the
// cache, which is the default.
func WithDenyCache(maxKeys int) LimiterOption {
	return func(c *limiterConfig) { c.denyCacheKeys = maxKeys }
}

// WithLimiterHooks sets observability callbacks.
func WithLimiterHooks(h *Hooks) LimiterOption {
	return func(c *limiterConfig) { c.hooks = h }
}

// WithLimiterLogger logs fail policy activations and breaker changes at
// Warn level, at most once per 10 seconds per limiter. Default nil, which
// disables logging.
func WithLimiterLogger(l *slog.Logger) LimiterOption {
	return func(c *limiterConfig) { c.logger = l }
}
