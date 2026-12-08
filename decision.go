// SPDX-License-Identifier: Apache-2.0

package clepsydra

import (
	"strconv"
	"time"
)

// Outcome is the result category of an admission decision.
type Outcome uint8

const (
	// OutcomeAllowed means the request was admitted.
	OutcomeAllowed Outcome = iota
	// OutcomeRateLimited means the key's quota is exhausted (HTTP 429).
	OutcomeRateLimited
	// OutcomeOverloaded means the shedder is at its concurrency limit
	// (HTTP 503).
	OutcomeOverloaded
	// OutcomeStoreUnavailable means the store failed and the fail policy
	// is FailClosed (HTTP 503).
	OutcomeStoreUnavailable
)

// String returns a lowercase snake_case name suitable for logs and metric
// labels.
func (o Outcome) String() string {
	switch o {
	case OutcomeAllowed:
		return "allowed"
	case OutcomeRateLimited:
		return "rate_limited"
	case OutcomeOverloaded:
		return "overloaded"
	case OutcomeStoreUnavailable:
		return "store_unavailable"
	default:
		return "Outcome(" + strconv.Itoa(int(o)) + ")"
	}
}

// Decision is the result of an admission check and carries everything a
// protocol adapter needs to build its response.
type Decision struct {
	Outcome Outcome
	// Rule is the name of the deciding rule, or "" when the shedder
	// decided.
	Rule string
	// Limit is the Burst of the deciding quota.
	Limit int64
	// Window is Burst × EmissionInterval of the deciding quota.
	Window time.Duration
	// Remaining is the number of units available after this decision.
	Remaining int64
	// RetryAfter is how long to wait before retrying; 0 when allowed.
	RetryAfter time.Duration
	// ResetAfter is the time until the bucket is full again.
	ResetAfter time.Duration
	// NextUnit is the time until Remaining grows by one.
	NextUnit time.Duration
	// Degraded is true when the fail policy decided instead of the store.
	Degraded bool
}

// OK reports whether the request was admitted.
func (d Decision) OK() bool { return d.Outcome == OutcomeAllowed }

// Priority ranks requests for load shedding.
type Priority uint8

const (
	// PriorityDefault is the priority of ordinary requests.
	PriorityDefault Priority = iota
	// PriorityCritical requests are shed last.
	PriorityCritical
	// PrioritySheddable requests are shed first.
	PrioritySheddable
)

// Signal tells the shedder how a request finished.
type Signal uint8

const (
	// SignalSuccess means the request completed normally; its round-trip
	// time is used as a latency sample.
	SignalSuccess Signal = iota
	// SignalDropped marks an overload symptom such as a timeout, an
	// upstream 503 or 504, or a panic.
	SignalDropped
	// SignalIgnored releases the slot without a sample, for example when
	// the client canceled or a rate limit rule denied the request.
	SignalIgnored
)
