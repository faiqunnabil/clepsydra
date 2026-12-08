// SPDX-License-Identifier: Apache-2.0

package clepsydra

type fixedLimit int

// Fixed returns a Limit that never changes. Use it for long-lived streams,
// as a fallback when an adaptive limit misbehaves, or as a tuned static
// baseline.
func Fixed(n int) Limit { return fixedLimit(n) }

func (f fixedLimit) InitialLimit() int { return int(f) }

func (f fixedLimit) Update(Window) int { return int(f) }
