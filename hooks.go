// SPDX-License-Identifier: Apache-2.0

package clepsydra

import (
	"context"
	"time"
)

// Hooks receives observability events. Every field is optional. Events
// never carry raw keys such as IP addresses or API keys.
//
// Hooks is a struct of functions rather than an interface so new events
// can be added without breaking existing users. Callbacks run on the
// request path and must be fast and safe for concurrent use.
type Hooks struct {
	OnDecision     func(ctx context.Context, e DecisionEvent)
	OnStoreCall    func(e StoreEvent)
	OnLimitChange  func(e LimitEvent)
	OnShed         func(e ShedEvent)
	OnBreakerState func(e BreakerEvent)
}

// DecisionEvent describes one Limiter decision.
type DecisionEvent struct {
	Rule     string
	Outcome  Outcome
	Degraded bool
	Cost     int64
	// DenyCached is true when the local deny cache answered without
	// calling the store.
	DenyCached bool
}

// StoreEvent describes one store call.
type StoreEvent struct {
	Rule     string
	Duration time.Duration
	Err      error
}

// LimitEvent describes a shedder window closing.
type LimitEvent struct {
	Shedder  string
	Old, New int
	Window   Window
}

// ShedEvent describes a request rejected by a shedder.
type ShedEvent struct {
	Shedder  string
	Priority Priority
	InFlight int
	Limit    int
}

// BreakerEvent describes a store circuit breaker state change. From and
// To are "closed", "open" or "half-open".
type BreakerEvent struct {
	Rule string
	From string
	To   string
}
