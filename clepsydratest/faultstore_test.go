// SPDX-License-Identifier: Apache-2.0

package clepsydratest_test

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/faiqunnabil/clepsydra"
	"github.com/faiqunnabil/clepsydra/clepsydratest"
	"github.com/faiqunnabil/clepsydra/memstore"
)

var (
	ctx   = context.Background()
	quota = clepsydra.Quota{Rate: clepsydra.PerSecond(1), Burst: 2}
	errX  = errors.New("injected")
)

func TestFaultStoreFailNext(t *testing.T) {
	fs := clepsydratest.NewFaultStore(memstore.New())
	fs.FailNext(2, errX)
	for range 2 {
		if _, err := fs.Take(ctx, "k", quota, 1); !errors.Is(err, errX) {
			t.Fatalf("err = %v, want injected", err)
		}
	}
	if r, err := fs.Take(ctx, "k", quota, 1); err != nil || !r.Allowed {
		t.Fatalf("third call: %+v, %v", r, err)
	}
	if fs.Calls() != 3 {
		t.Fatalf("Calls() = %d, want 3", fs.Calls())
	}
}

func TestFaultStoreLatency(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fs := clepsydratest.NewFaultStore(memstore.New())
		fs.SetLatency(50 * time.Millisecond)
		start := time.Now()
		if _, err := fs.Take(ctx, "k", quota, 1); err != nil {
			t.Fatal(err)
		}
		if time.Since(start) != 50*time.Millisecond {
			t.Fatalf("took %v, want 50ms", time.Since(start))
		}
		c, cancel := context.WithTimeout(ctx, 10*time.Millisecond)
		defer cancel()
		if _, err := fs.Take(c, "k", quota, 1); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("err = %v, want deadline exceeded", err)
		}
	})
}

func TestFaultStoreOptionalInterfaces(t *testing.T) {
	fs := clepsydratest.NewFaultStore(memstore.New())
	if _, err := fs.Take(ctx, "k", quota, 2); err != nil {
		t.Fatal(err)
	}
	if err := fs.Refund(ctx, "k", quota, 1); err != nil {
		t.Fatal(err)
	}
	if err := fs.Reset(ctx, "k"); err != nil {
		t.Fatal(err)
	}
	fs.FailNext(2, errX)
	if err := fs.Refund(ctx, "k", quota, 1); !errors.Is(err, errX) {
		t.Fatalf("Refund err = %v", err)
	}
	if err := fs.Reset(ctx, "k"); !errors.Is(err, errX) {
		t.Fatalf("Reset err = %v", err)
	}

	bare := clepsydratest.NewFaultStore(takeOnly{memstore.New()})
	if err := bare.Refund(ctx, "k", quota, 1); !errors.Is(err, clepsydra.ErrNotSupported) {
		t.Fatalf("Refund on Take-only store = %v", err)
	}
	if err := bare.Reset(ctx, "k"); !errors.Is(err, clepsydra.ErrNotSupported) {
		t.Fatalf("Reset on Take-only store = %v", err)
	}
}

type takeOnly struct{ clepsydra.Store }

func TestConformanceOnFaultStore(t *testing.T) {
	clepsydratest.StoreConformance(t, func(*testing.T) clepsydra.Store {
		return clepsydratest.NewFaultStore(memstore.New())
	})
}

func TestConformanceSkipsMissingExtensions(t *testing.T) {
	clepsydratest.StoreConformance(t, func(*testing.T) clepsydra.Store { return takeOnly{memstore.New()} })
}
