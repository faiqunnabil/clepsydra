// SPDX-License-Identifier: Apache-2.0

// Package clepsydratest provides helpers for testing clepsydra stores and
// the code that uses them.
package clepsydratest

import (
	"context"
	"sync"
	"time"

	"github.com/faiqunnabil/clepsydra"
)

// FaultStore wraps a store and injects errors and latency, to test fail
// policies and circuit breakers. It is safe for concurrent use.
type FaultStore struct {
	inner clepsydra.Store

	mu       sync.Mutex
	failures int
	err      error
	latency  time.Duration
	calls    int
}

// NewFaultStore wraps inner.
func NewFaultStore(inner clepsydra.Store) *FaultStore {
	return &FaultStore{inner: inner}
}

// FailNext makes the next n calls return err without reaching the inner
// store.
func (f *FaultStore) FailNext(n int, err error) {
	f.mu.Lock()
	f.failures, f.err = n, err
	f.mu.Unlock()
}

// SetLatency delays every call by d, or until the call's context is done.
func (f *FaultStore) SetLatency(d time.Duration) {
	f.mu.Lock()
	f.latency = d
	f.mu.Unlock()
}

// Calls returns how many calls reached the FaultStore, including failed
// ones.
func (f *FaultStore) Calls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

// Take implements clepsydra.Store.
func (f *FaultStore) Take(ctx context.Context, key string, q clepsydra.Quota, cost int64) (clepsydra.Result, error) {
	if err := f.before(ctx); err != nil {
		return clepsydra.Result{}, err
	}
	return f.inner.Take(ctx, key, q, cost)
}

// Refund implements clepsydra.Refunder when the inner store does.
func (f *FaultStore) Refund(ctx context.Context, key string, q clepsydra.Quota, cost int64) error {
	rf, ok := f.inner.(clepsydra.Refunder)
	if !ok {
		return clepsydra.ErrNotSupported
	}
	if err := f.before(ctx); err != nil {
		return err
	}
	return rf.Refund(ctx, key, q, cost)
}

// Reset implements clepsydra.Resetter when the inner store does.
func (f *FaultStore) Reset(ctx context.Context, key string) error {
	rs, ok := f.inner.(clepsydra.Resetter)
	if !ok {
		return clepsydra.ErrNotSupported
	}
	if err := f.before(ctx); err != nil {
		return err
	}
	return rs.Reset(ctx, key)
}

func (f *FaultStore) before(ctx context.Context) error {
	f.mu.Lock()
	f.calls++
	latency := f.latency
	var err error
	if f.failures > 0 {
		f.failures--
		err = f.err
	}
	f.mu.Unlock()

	if latency > 0 {
		timer := time.NewTimer(latency)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return err
}
