// SPDX-License-Identifier: Apache-2.0

// Command redis shares one rate limit across every instance of a service
// through Redis, falling back to local limits if Redis is unreachable.
package main

import (
	"cmp"
	"log"
	"net/http"
	"os"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/faiqunnabil/clepsydra"
	"github.com/faiqunnabil/clepsydra/httpgate"
	"github.com/faiqunnabil/clepsydra/memstore"
	"github.com/faiqunnabil/clepsydra/redisstore"
)

func newHandler(client *redis.Client) (http.Handler, error) {
	store, err := redisstore.New(client)
	if err != nil {
		return nil, err
	}
	perKey, err := clepsydra.NewLimiter("per-key", store,
		clepsydra.Quota{Rate: clepsydra.PerMinute(1000), Burst: 100},
		// Each of four instances enforces a quarter of the quota locally
		// while Redis is down.
		clepsydra.WithFailPolicy(clepsydra.FailLocal(memstore.New(), 0.25)),
		clepsydra.WithStoreTimeout(50*time.Millisecond))
	if err != nil {
		return nil, err
	}
	gate, err := clepsydra.NewGate()
	if err != nil {
		return nil, err
	}
	mw := httpgate.Middleware(gate, httpgate.WithRules(
		httpgate.Rule{Limiter: perKey, Key: httpgate.Header("X-Api-Key")},
	))
	return mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) })), nil
}

func run() error {
	client := redis.NewClient(&redis.Options{
		Addr:                  cmp.Or(os.Getenv("REDIS_ADDR"), "localhost:6379"),
		ContextTimeoutEnabled: true,
	})
	defer func() { _ = client.Close() }()
	h, err := newHandler(client)
	if err != nil {
		return err
	}
	srv := &http.Server{Addr: ":8080", Handler: h, ReadHeaderTimeout: 5 * time.Second}
	return srv.ListenAndServe()
}

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}
