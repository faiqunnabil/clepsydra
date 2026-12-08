// SPDX-License-Identifier: Apache-2.0

// Command chi limits each authenticated user of a chi router, with a
// cheaper per-IP limit in front of authentication.
package main

import (
	"context"
	"log"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/faiqunnabil/clepsydra"
	"github.com/faiqunnabil/clepsydra/httpgate"
	"github.com/faiqunnabil/clepsydra/memstore"
)

type userKey struct{}

// authenticate stands in for real authentication: it trusts the
// X-User header and stores the identity in the request context.
func authenticate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user := r.Header.Get("X-User")
		if user == "" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), userKey{}, user)))
	})
}

func newRouter() (http.Handler, error) {
	store := memstore.New()
	perIP, err := clepsydra.NewLimiter("per-ip", store, clepsydra.Quota{Rate: clepsydra.PerSecond(50), Burst: 100})
	if err != nil {
		return nil, err
	}
	perUser, err := clepsydra.NewLimiter("per-user", store, clepsydra.Quota{Rate: clepsydra.PerMinute(30), Burst: 5})
	if err != nil {
		return nil, err
	}
	gate, err := clepsydra.NewGate()
	if err != nil {
		return nil, err
	}
	clientIP, err := httpgate.ClientIP(httpgate.IPConfig{})
	if err != nil {
		return nil, err
	}

	r := chi.NewRouter()
	r.Use(httpgate.Middleware(gate, httpgate.WithRules(httpgate.Rule{Limiter: perIP, Key: clientIP})))
	r.Group(func(r chi.Router) {
		r.Use(authenticate)
		r.Use(httpgate.Middleware(gate, httpgate.WithRules(
			httpgate.Rule{Limiter: perUser, Key: httpgate.ContextValue(userKey{})},
		)))
		r.Get("/orders", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("[]")) })
	})
	return r, nil
}

func main() {
	h, err := newRouter()
	if err != nil {
		log.Fatal(err)
	}
	srv := &http.Server{Addr: ":8080", Handler: h, ReadHeaderTimeout: 5 * time.Second}
	log.Fatal(srv.ListenAndServe())
}
