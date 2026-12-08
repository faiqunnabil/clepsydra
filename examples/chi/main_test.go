// SPDX-License-Identifier: Apache-2.0

package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestPerUserLimit(t *testing.T) {
	h, err := newRouter()
	if err != nil {
		t.Fatal(err)
	}
	get := func(user string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, "/orders", nil)
		r.Header.Set("X-User", user)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		return rec
	}
	for i := range 5 {
		if rec := get("alice"); rec.Code != http.StatusOK {
			t.Fatalf("request %d: status %d", i, rec.Code)
		}
	}
	rec := get("alice")
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("sixth request: status %d", rec.Code)
	}
	if got := rec.Header().Get("RateLimit"); got != `"per-user";a=0;w=2` {
		t.Fatalf("RateLimit = %q", got)
	}
	if rec := get("bob"); rec.Code != http.StatusOK {
		t.Fatalf("other user: status %d", rec.Code)
	}
}
