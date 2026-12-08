// SPDX-License-Identifier: Apache-2.0

// Package gcra implements the Generic Cell Rate Algorithm as pure int64
// functions. All times are non-negative and share one caller-chosen unit
// (nanoseconds in memory, microseconds in Redis); the theoretical arrival
// time (TAT) is the only state.
package gcra

import "math"

// Result is the outcome of a Take.
type Result struct {
	Allowed    bool
	Remaining  int64
	RetryAfter int64
	ResetAfter int64
}

// Take applies GCRA to a request of cost units at time now.
//
// tat is the stored TAT, or any value <= now when the key has no state.
// interval is the emission interval T and tau the burst tolerance
// T × burst. The caller must store newTAT only when the request is
// allowed and cost > 0. ok is false when tat + T × cost overflows int64.
func Take(tat, now, interval, tau, cost int64) (newTAT int64, r Result, ok bool) {
	tat = max(tat, now)
	if cost > 0 && interval > (math.MaxInt64-tat)/cost {
		return tat, Result{}, false
	}
	newTAT = tat + interval*cost
	allowAt := newTAT - tau
	if now < allowAt {
		return tat, Result{
			Remaining:  remaining(now, tat, interval, tau),
			RetryAfter: allowAt - now,
			ResetAfter: tat - now,
		}, true
	}
	return newTAT, Result{
		Allowed:    true,
		Remaining:  remaining(now, newTAT, interval, tau),
		ResetAfter: newTAT - now,
	}, true
}

// Refund returns cost units to the bucket. The result never moves the TAT
// before now, so the bucket is never fuller than full.
func Refund(tat, now, interval, cost int64) int64 {
	tat = max(tat, now)
	if cost <= 0 {
		return tat
	}
	if interval > (tat-now)/cost {
		return now
	}
	return tat - interval*cost
}

func remaining(now, tat, interval, tau int64) int64 {
	free := now - (tat - tau)
	if free <= 0 {
		return 0
	}
	return free / interval
}
