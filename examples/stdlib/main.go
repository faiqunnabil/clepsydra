// SPDX-License-Identifier: Apache-2.0

// Command stdlib protects a net/http server with a per-IP rate limit and
// adaptive load shedding.
package main

import (
	"fmt"
	"log"
	"net/http"
	"net/netip"
	"time"

	"github.com/faiqunnabil/clepsydra"
	"github.com/faiqunnabil/clepsydra/httpgate"
	"github.com/faiqunnabil/clepsydra/memstore"
)

func newHandler() (http.Handler, error) {
	perIP, err := clepsydra.NewLimiter("per-ip", memstore.New(),
		clepsydra.Quota{Rate: clepsydra.PerMinute(60), Burst: 20})
	if err != nil {
		return nil, err
	}
	limit, err := clepsydra.Gradient2(clepsydra.Gradient2Config{})
	if err != nil {
		return nil, err
	}
	shedder, err := clepsydra.NewShedder(limit)
	if err != nil {
		return nil, err
	}
	gate, err := clepsydra.NewGate(clepsydra.WithShedder(shedder))
	if err != nil {
		return nil, err
	}
	clientIP, err := httpgate.ClientIP(httpgate.IPConfig{
		TrustedProxies: []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")},
	})
	if err != nil {
		return nil, err
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	mux.HandleFunc("GET /hello", func(w http.ResponseWriter, _ *http.Request) { _, _ = fmt.Fprintln(w, "hello") })

	mw := httpgate.Middleware(gate,
		httpgate.WithRules(httpgate.Rule{Limiter: perIP, Key: clientIP}),
		httpgate.WithExempt(func(r *http.Request) bool { return r.URL.Path == "/healthz" }),
	)
	return mw(mux), nil
}

func main() {
	h, err := newHandler()
	if err != nil {
		log.Fatal(err)
	}
	srv := &http.Server{Addr: ":8080", Handler: h, ReadHeaderTimeout: 5 * time.Second}
	log.Fatal(srv.ListenAndServe())
}
