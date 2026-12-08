// SPDX-License-Identifier: Apache-2.0

package clepsydra

import (
	"errors"
	"math"
	"time"
)

type failMode uint8

const (
	failOpen failMode = iota
	failClosed
	failLocal
)

// FailPolicy decides what a Limiter does when its store fails, times out
// or is cut off by the circuit breaker.
type FailPolicy struct {
	mode     failMode
	fallback Store
	scale    float64
}

// FailOpen admits requests while the store is unavailable. It is the
// default and favors availability.
func FailOpen() FailPolicy { return FailPolicy{mode: failOpen} }

// FailClosed rejects requests with OutcomeStoreUnavailable while the store
// is unavailable. Use it when a quota must never be exceeded, such as a
// paid plan.
func FailClosed() FailPolicy { return FailPolicy{mode: failClosed} }

// FailLocal falls back to another store, usually a memstore, while the
// primary store is unavailable. The quota's rate and burst are multiplied
// by scale, which should be 1 divided by the number of instances sharing
// the primary store. scale must be in (0, 1].
func FailLocal(fallback Store, scale float64) FailPolicy {
	return FailPolicy{mode: failLocal, fallback: fallback, scale: scale}
}

func (p FailPolicy) validate() error {
	if p.mode != failLocal {
		return nil
	}
	if p.fallback == nil {
		return errors.New("clepsydra: FailLocal needs a fallback store")
	}
	if !(p.scale > 0 && p.scale <= 1) {
		return errors.New("clepsydra: FailLocal scale must be in (0, 1]")
	}
	return nil
}

// scaleQuota slows the rate and shrinks the burst by scale, keeping the
// result valid.
func scaleQuota(q Quota, scale float64) Quota {
	period := time.Duration(math.MaxInt64)
	if p := float64(q.Rate.Period) / scale; p < float64(math.MaxInt64) {
		period = time.Duration(p)
	}
	scaled := Quota{
		Rate:  Rate{Count: q.Rate.Count, Period: period},
		Burst: max(1, int64(math.Ceil(float64(q.Burst)*scale))),
	}
	if scaled.Validate() != nil {
		scaled.Burst = 1
	}
	return scaled
}
