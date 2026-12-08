// SPDX-License-Identifier: Apache-2.0

package clepsydra

import (
	"context"
	"time"
)

// Store holds GCRA state. Implementations must be atomic per key and safe
// for concurrent use.
//
// The key passed to a Store method is only valid until the method
// returns: Limiter builds it in a reused buffer. An implementation that
// keeps the key, for example as a map entry, must copy it with
// strings.Clone.
type Store interface {
	// Take applies GCRA to key with quota q and cost units. Cost 0 is a
	// peek. A denied request must leave the state unchanged.
	Take(ctx context.Context, key string, q Quota, cost int64) (Result, error)
}

// Result is the outcome of a Store.Take.
type Result struct {
	Allowed    bool
	Remaining  int64
	RetryAfter time.Duration
	ResetAfter time.Duration
}

// Resetter is an optional Store extension that deletes a key's state.
type Resetter interface {
	Reset(ctx context.Context, key string) error
}

// Refunder is an optional Store extension that returns units to a key.
type Refunder interface {
	// Refund returns cost units. The TAT never moves before now, so the
	// bucket is never fuller than full.
	Refund(ctx context.Context, key string, q Quota, cost int64) error
}
