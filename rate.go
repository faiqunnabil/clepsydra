// SPDX-License-Identifier: Apache-2.0

package clepsydra

import (
	"fmt"
	"math"
	"time"
)

// minEmissionInterval matches the microsecond resolution of the Redis store.
const minEmissionInterval = time.Microsecond

// Rate is a sustained rate of Count units per Period.
type Rate struct {
	Count  int64
	Period time.Duration
}

// PerSecond returns a Rate of n units per second.
func PerSecond(n int64) Rate { return Rate{Count: n, Period: time.Second} }

// PerMinute returns a Rate of n units per minute.
func PerMinute(n int64) Rate { return Rate{Count: n, Period: time.Minute} }

// PerHour returns a Rate of n units per hour.
func PerHour(n int64) Rate { return Rate{Count: n, Period: time.Hour} }

// Every returns a Rate of one unit per interval.
func Every(interval time.Duration) Rate { return Rate{Count: 1, Period: interval} }

// Quota is a sustained Rate plus the maximum burst size.
type Quota struct {
	Rate Rate
	// Burst is the number of units that may be consumed at once from a
	// full bucket. It must be at least 1.
	Burst int64
}

// Validate returns an error wrapping ErrInvalidQuota if Count < 1,
// Period <= 0, Burst < 1, the emission interval is below 1µs (the
// resolution of the Redis store), or Burst × EmissionInterval overflows
// a time.Duration.
func (q Quota) Validate() error {
	switch {
	case q.Rate.Count < 1:
		return fmt.Errorf("%w: rate count %d is less than 1", ErrInvalidQuota, q.Rate.Count)
	case q.Rate.Period <= 0:
		return fmt.Errorf("%w: rate period %v is not positive", ErrInvalidQuota, q.Rate.Period)
	case q.Burst < 1:
		return fmt.Errorf("%w: burst %d is less than 1", ErrInvalidQuota, q.Burst)
	}
	t := q.EmissionInterval()
	if t < minEmissionInterval {
		return fmt.Errorf("%w: emission interval %v is below the %v minimum", ErrInvalidQuota, t, minEmissionInterval)
	}
	if q.Burst > math.MaxInt64/int64(t) {
		return fmt.Errorf("%w: burst %d × emission interval %v overflows", ErrInvalidQuota, q.Burst, t)
	}
	return nil
}

// EmissionInterval returns Period / Count, the ideal spacing between two
// units, truncated to whole nanoseconds. It returns 0 if Count < 1.
func (q Quota) EmissionInterval() time.Duration {
	if q.Rate.Count < 1 {
		return 0
	}
	return q.Rate.Period / time.Duration(q.Rate.Count)
}
