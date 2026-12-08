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
