// SPDX-License-Identifier: Apache-2.0

package clepsydra

import "errors"

var (
	// ErrInvalidQuota is returned when a Quota fails validation.
	ErrInvalidQuota = errors.New("clepsydra: invalid quota")
	// ErrCostExceedsBurst is returned when a request costs more units than
	// the quota's burst, so it can never be admitted.
	ErrCostExceedsBurst = errors.New("clepsydra: cost exceeds burst")
	// ErrNotSupported is returned when the store does not implement an
	// optional operation.
	ErrNotSupported = errors.New("clepsydra: operation not supported by store")
	// ErrStoreTimeout is returned when a store call exceeds its timeout.
	ErrStoreTimeout = errors.New("clepsydra: store timeout")
	// ErrBreakerOpen is returned when the store circuit breaker is open and
	// the store was not called.
	ErrBreakerOpen = errors.New("clepsydra: store circuit breaker open")
)
