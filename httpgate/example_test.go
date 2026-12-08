// SPDX-License-Identifier: Apache-2.0

package httpgate_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"

	"github.com/faiqunnabil/clepsydra"
	"github.com/faiqunnabil/clepsydra/httpgate"
	"github.com/faiqunnabil/clepsydra/memstore"
)

func ExampleMiddleware() {
	store := memstore.New()
	perIP, err := clepsydra.NewLimiter("per-ip", store, clepsydra.Quota{Rate: clepsydra.PerMinute(60), Burst: 2})
	if err != nil {
		panic(err)
	}
	clientIP, err := httpgate.ClientIP(httpgate.IPConfig{
		TrustedProxies: []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")},
	})
	if err != nil {
		panic(err)
	}
	limit, err := clepsydra.Gradient2(clepsydra.Gradient2Config{})
	if err != nil {
		panic(err)
	}
	shedder, err := clepsydra.NewShedder(limit)
	if err != nil {
		panic(err)
	}
	gate, err := clepsydra.NewGate(clepsydra.WithShedder(shedder))
	if err != nil {
		panic(err)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) { _, _ = fmt.Fprint(w, "hello") })
	handler := httpgate.Middleware(gate,
		httpgate.WithRules(httpgate.Rule{Limiter: perIP, Key: clientIP}),
		httpgate.WithExempt(func(r *http.Request) bool { return r.URL.Path == "/healthz" }),
	)(mux)

	for range 3 {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.RemoteAddr = "10.0.0.1:4000"
		r.Header.Set("X-Forwarded-For", "203.0.113.9")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, r)
		fmt.Println(rec.Code, rec.Header().Get("RateLimit"))
	}
	// Output:
	// 200 "per-ip";a=1;w=1
	// 200 "per-ip";a=0;w=1
	// 429 "per-ip";a=0;w=1
}

func ExampleClientIP() {
	clientIP, err := httpgate.ClientIP(httpgate.IPConfig{
		TrustedProxies: []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")},
	})
	if err != nil {
		panic(err)
	}

	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.RemoteAddr = "10.0.0.7:51000"
	r.Header.Set("X-Forwarded-For", "198.51.100.1, 2001:db8:aa:bb::1, 10.0.0.2")
	key, _ := clientIP(r)
	fmt.Println(key)
	// Output: 2001:db8:aa:bb::/64
}
