// SPDX-License-Identifier: Apache-2.0

package redisstore_test

import (
	"context"
	"fmt"

	"github.com/redis/go-redis/v9"

	"github.com/faiqunnabil/clepsydra"
	"github.com/faiqunnabil/clepsydra/redisstore"
)

func ExampleNew() {
	client := redis.NewClient(&redis.Options{Addr: "localhost:6379", ContextTimeoutEnabled: true})
	defer func() { _ = client.Close() }()

	store, err := redisstore.New(client)
	if err != nil {
		panic(err)
	}
	limiter, err := clepsydra.NewLimiter("per-key", store,
		clepsydra.Quota{Rate: clepsydra.PerMinute(1000), Burst: 100},
		clepsydra.WithFailPolicy(clepsydra.FailOpen()))
	if err != nil {
		panic(err)
	}

	d, err := limiter.Allow(context.Background(), "api-key-123")
	if err != nil {
		fmt.Println("store unavailable, decided by fail policy:", d.OK())
		return
	}
	fmt.Println(d.OK(), d.Remaining)
}
