// SPDX-License-Identifier: Apache-2.0

package main

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/redis/go-redis/v9"
)

// TestFallsBackWhenRedisIsDown runs without Redis: every store call fails,
// so FailLocal enforces a quarter of the burst in memory. The fallback
// keeps refilling at a quarter of the rate while the test runs.
func TestFallsBackWhenRedisIsDown(t *testing.T) {
	client := redis.NewClient(&redis.Options{Addr: "127.0.0.1:1", ContextTimeoutEnabled: true, MaxRetries: -1, DialerRetries: 1})
	defer func() { _ = client.Close() }()
	h, err := newHandler(client)
	if err != nil {
		t.Fatal(err)
	}
	allowed := 0
	for range 40 {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.Header.Set("X-Api-Key", "key-1")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		if rec.Code == http.StatusOK {
			allowed++
		}
	}
	if allowed < 25 || allowed == 40 {
		t.Fatalf("allowed %d of 40 requests, want the local burst of 25 plus refill, not all", allowed)
	}
}
