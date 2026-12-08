// SPDX-License-Identifier: Apache-2.0

//go:build race

package clepsydra_test

// raceEnabled skips allocation checks: the race detector makes sync.Pool
// drop items at random.
const raceEnabled = true
