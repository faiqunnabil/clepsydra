// SPDX-License-Identifier: Apache-2.0

package grpcgate_test

import (
	"google.golang.org/grpc"

	"github.com/faiqunnabil/clepsydra"
	"github.com/faiqunnabil/clepsydra/grpcgate"
	"github.com/faiqunnabil/clepsydra/memstore"
)

func ExampleUnaryServerInterceptor() {
	perCaller, err := clepsydra.NewLimiter("per-caller", memstore.New(),
		clepsydra.Quota{Rate: clepsydra.PerSecond(50), Burst: 100})
	if err != nil {
		panic(err)
	}
	callerIP, err := grpcgate.PeerIP(grpcgate.IPConfig{})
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
	unaryGate, err := clepsydra.NewGate(clepsydra.WithShedder(shedder))
	if err != nil {
		panic(err)
	}
	// Long-lived streams get their own fixed concurrency budget.
	streams, err := clepsydra.NewShedder(clepsydra.Fixed(200))
	if err != nil {
		panic(err)
	}
	streamGate, err := clepsydra.NewGate(clepsydra.WithShedder(streams))
	if err != nil {
		panic(err)
	}

	rules := grpcgate.WithRules(grpcgate.Rule{Limiter: perCaller, Key: callerIP})
	server := grpc.NewServer(
		grpc.UnaryInterceptor(grpcgate.UnaryServerInterceptor(unaryGate, rules)),
		grpc.StreamInterceptor(grpcgate.StreamServerInterceptor(streamGate, rules)),
	)
	defer server.Stop()
}
