// SPDX-License-Identifier: Apache-2.0

// Command grpc protects a gRPC server: unary calls share an adaptive
// limit and a per-caller rate limit, while streams get a fixed budget.
package main

import (
	"context"
	"log"
	"net"

	"google.golang.org/grpc"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"

	"github.com/faiqunnabil/clepsydra"
	"github.com/faiqunnabil/clepsydra/grpcgate"
	"github.com/faiqunnabil/clepsydra/memstore"
)

func newServer() (*grpc.Server, error) {
	perCaller, err := clepsydra.NewLimiter("per-caller", memstore.New(),
		clepsydra.Quota{Rate: clepsydra.PerSecond(1), Burst: 3})
	if err != nil {
		return nil, err
	}
	callerIP, err := grpcgate.PeerIP(grpcgate.IPConfig{})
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
	unary, err := clepsydra.NewGate(clepsydra.WithShedder(shedder))
	if err != nil {
		return nil, err
	}
	streamSlots, err := clepsydra.NewShedder(clepsydra.Fixed(100), clepsydra.WithShedderName("streams"))
	if err != nil {
		return nil, err
	}
	streams, err := clepsydra.NewGate(clepsydra.WithShedder(streamSlots))
	if err != nil {
		return nil, err
	}

	rules := grpcgate.WithRules(grpcgate.Rule{Limiter: perCaller, Key: callerIP})
	srv := grpc.NewServer(
		grpc.UnaryInterceptor(grpcgate.UnaryServerInterceptor(unary, rules)),
		grpc.StreamInterceptor(grpcgate.StreamServerInterceptor(streams, rules)),
	)
	healthpb.RegisterHealthServer(srv, health.NewServer())
	srv.RegisterService(&greeterDesc, struct{}{})
	return srv, nil
}

// greeterDesc is a hand-written service so the example needs no
// generated code; it reuses the health check messages.
var greeterDesc = grpc.ServiceDesc{
	ServiceName: "example.Greeter",
	HandlerType: (*any)(nil),
	Methods:     []grpc.MethodDesc{{MethodName: "Hello", Handler: hello}},
}

func hello(srv any, ctx context.Context, dec func(any) error, interceptor grpc.UnaryServerInterceptor) (any, error) {
	in := new(healthpb.HealthCheckRequest)
	if err := dec(in); err != nil {
		return nil, err
	}
	handler := func(context.Context, any) (any, error) {
		return &healthpb.HealthCheckResponse{Status: healthpb.HealthCheckResponse_SERVING}, nil
	}
	if interceptor == nil {
		return handler(ctx, in)
	}
	return interceptor(ctx, in, &grpc.UnaryServerInfo{Server: srv, FullMethod: "/example.Greeter/Hello"}, handler)
}

func main() {
	srv, err := newServer()
	if err != nil {
		log.Fatal(err)
	}
	lis, err := net.Listen("tcp", ":50051") //nolint:gosec // an example server listens on every interface
	if err != nil {
		log.Fatal(err)
	}
	log.Fatal(srv.Serve(lis))
}
