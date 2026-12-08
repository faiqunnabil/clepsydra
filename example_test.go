// SPDX-License-Identifier: Apache-2.0

package clepsydra_test

import (
	"context"
	"fmt"

	"github.com/faiqunnabil/clepsydra"
	"github.com/faiqunnabil/clepsydra/memstore"
)

func ExampleLimiter() {
	limiter, err := clepsydra.NewLimiter("per-user", memstore.New(),
		clepsydra.Quota{Rate: clepsydra.PerMinute(60), Burst: 3})
	if err != nil {
		panic(err)
	}

	for range 4 {
		d, _ := limiter.Allow(context.Background(), "user-42")
		fmt.Println(d.Outcome, d.Remaining)
	}
	// Output:
	// allowed 2
	// allowed 1
	// allowed 0
	// rate_limited 0
}

func ExampleLimiter_AllowQuota() {
	limiter, err := clepsydra.NewLimiter("per-tenant", memstore.New(),
		clepsydra.Quota{Rate: clepsydra.PerMinute(100), Burst: 20})
	if err != nil {
		panic(err)
	}
	pro := clepsydra.Quota{Rate: clepsydra.PerMinute(1000), Burst: 100}

	d, _ := limiter.AllowQuota(context.Background(), "tenant-7", pro, 1)
	fmt.Println(d.Limit, d.Remaining)
	// Output: 100 99
}

func ExampleShedder() {
	limit, err := clepsydra.Gradient2(clepsydra.Gradient2Config{Initial: 50, Max: 200})
	if err != nil {
		panic(err)
	}
	shedder, err := clepsydra.NewShedder(limit)
	if err != nil {
		panic(err)
	}

	token, ok := shedder.Acquire(clepsydra.PriorityCritical)
	if !ok {
		return
	}
	fmt.Println(shedder.InFlight())
	token.Done(clepsydra.SignalSuccess)
	fmt.Println(shedder.InFlight())
	// Output:
	// 1
	// 0
}

func ExampleGate() {
	store := memstore.New()
	perIP, _ := clepsydra.NewLimiter("per-ip", store, clepsydra.Quota{Rate: clepsydra.PerSecond(100), Burst: 200})
	perUser, _ := clepsydra.NewLimiter("per-user", store, clepsydra.Quota{Rate: clepsydra.PerMinute(60), Burst: 2})
	shedder, _ := clepsydra.NewShedder(clepsydra.Fixed(100))
	gate, err := clepsydra.NewGate(clepsydra.WithShedder(shedder))
	if err != nil {
		panic(err)
	}

	for range 3 {
		admission, d := gate.Admit(context.Background(), clepsydra.PriorityDefault,
			clepsydra.Check{Limiter: perIP, Key: "203.0.113.9"},
			clepsydra.Check{Limiter: perUser, Key: "user-42"})
		fmt.Println(d.Outcome, d.Rule, d.Remaining)
		if d.OK() {
			admission.Done(clepsydra.SignalSuccess)
		}
	}
	// Output:
	// allowed per-user 1
	// allowed per-user 0
	// rate_limited per-user 0
}
