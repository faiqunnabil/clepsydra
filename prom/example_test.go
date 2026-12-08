// SPDX-License-Identifier: Apache-2.0

package prom_test

import (
	"net/http"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/faiqunnabil/clepsydra"
	"github.com/faiqunnabil/clepsydra/memstore"
	"github.com/faiqunnabil/clepsydra/prom"
)

func Example() {
	metrics := prom.New()
	prometheus.MustRegister(metrics)

	store := memstore.New()
	metrics.WatchMemstore(store)
	limiter, err := clepsydra.NewLimiter("per-ip", store, clepsydra.Quota{Rate: clepsydra.PerSecond(10), Burst: 20},
		clepsydra.WithLimiterHooks(metrics.Hooks()))
	if err != nil {
		panic(err)
	}
	shedder, err := clepsydra.NewShedder(clepsydra.Fixed(100), clepsydra.WithShedderName("api"),
		clepsydra.WithShedderHooks(metrics.Hooks()))
	if err != nil {
		panic(err)
	}
	metrics.WatchShedder(shedder)
	_, _ = limiter, shedder

	http.Handle("/metrics", promhttp.Handler())
}
