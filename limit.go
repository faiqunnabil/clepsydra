// SPDX-License-Identifier: Apache-2.0

package clepsydra

import "time"

// Limit is an algorithm that sets a shedder's concurrency limit.
type Limit interface {
	// InitialLimit is the limit before the first window closes.
	InitialLimit() int
	// Update is called once per window, never concurrently, and returns
	// the new limit. The shedder clamps the result to at least 1.
	Update(w Window) int
}

// Window aggregates the samples of one shedder window.
type Window struct {
	// Limit is the concurrency limit while the window was open.
	Limit int
	// Samples counts requests finished with SignalSuccess.
	Samples int
	// Dropped counts requests finished with SignalDropped.
	Dropped     int
	MinRTT      time.Duration
	AvgRTT      time.Duration
	MaxInFlight int
	Duration    time.Duration
}
