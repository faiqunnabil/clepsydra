// SPDX-License-Identifier: Apache-2.0

// Package clepsydra provides admission control for Go servers: per-key
// rate limiting with GCRA combined with adaptive, priority-aware load
// shedding, resolved into a single Decision per request.
//
// A Quota describes how much a key may consume: a sustained Rate plus a
// maximum Burst. A Decision reports whether a request was admitted and
// carries the values needed to build protocol responses such as HTTP
// RateLimit headers and Retry-After.
//
// The package is under active development and its API is not yet stable.
package clepsydra
