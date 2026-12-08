// SPDX-License-Identifier: Apache-2.0

package grpcgate_test

import (
	"context"
	"errors"
	"io"
	"net"
	"strconv"
	"sync"
	"testing"
	"time"

	"go.uber.org/goleak"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	testpb "google.golang.org/grpc/interop/grpc_testing"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"

	"github.com/faiqunnabil/clepsydra"
	"github.com/faiqunnabil/clepsydra/clepsydratest"
	"github.com/faiqunnabil/clepsydra/grpcgate"
	"github.com/faiqunnabil/clepsydra/memstore"
)

func TestMain(m *testing.M) { goleak.VerifyTestMain(m) }

const (
	emptyCall  = "/grpc.testing.TestService/EmptyCall"
	duplexCall = "/grpc.testing.TestService/FullDuplexCall"
)

type service struct {
	testpb.UnimplementedTestServiceServer
	err     error
	release chan struct{}
}

func (s *service) EmptyCall(context.Context, *testpb.Empty) (*testpb.Empty, error) {
	if s.err != nil {
		return nil, s.err
	}
	return &testpb.Empty{}, nil
}

func (s *service) FullDuplexCall(stream grpc.BidiStreamingServer[testpb.StreamingOutputCallRequest, testpb.StreamingOutputCallResponse]) error {
	if s.release != nil {
		<-s.release
	}
	for {
		if _, err := stream.Recv(); errors.Is(err, io.EOF) {
			return s.err
		} else if err != nil {
			return err
		}
		if err := stream.Send(&testpb.StreamingOutputCallResponse{}); err != nil {
			return err
		}
	}
}

type recordLimit struct {
	mu      sync.Mutex
	windows []clepsydra.Window
}

func (l *recordLimit) InitialLimit() int { return 10 }

func (l *recordLimit) Update(w clepsydra.Window) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.windows = append(l.windows, w)
	return w.Limit
}

func (l *recordLimit) totals() (samples, dropped int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, w := range l.windows {
		samples += w.Samples
		dropped += w.Dropped
	}
	return samples, dropped
}

// newShedder closes a window on every finished request, so the recorded
// windows show exactly which signal each request reported.
func newShedder(t *testing.T, l clepsydra.Limit) *clepsydra.Shedder {
	t.Helper()
	s, err := clepsydra.NewShedder(l, clepsydra.WithWindow(time.Nanosecond, time.Nanosecond, 1))
	if err != nil {
		t.Fatal(err)
	}
	// Age the first window past the coarse monotonic clock tick on Windows.
	time.Sleep(20 * time.Millisecond)
	return s
}

func newGate(t *testing.T, opts ...clepsydra.GateOption) *clepsydra.Gate {
	t.Helper()
	g, err := clepsydra.NewGate(opts...)
	if err != nil {
		t.Fatal(err)
	}
	return g
}

func newLimiter(t *testing.T, name string, s clepsydra.Store, burst int64, opts ...clepsydra.LimiterOption) *clepsydra.Limiter {
	t.Helper()
	l, err := clepsydra.NewLimiter(name, s, clepsydra.Quota{Rate: clepsydra.PerMinute(60), Burst: burst}, opts...)
	if err != nil {
		t.Fatal(err)
	}
	return l
}

type harness struct {
	testpb.TestServiceClient
	conn *grpc.ClientConn
}

func start(t *testing.T, svc *service, g *clepsydra.Gate, opts ...grpcgate.Option) harness {
	t.Helper()
	lis := bufconn.Listen(1 << 20)
	srv := grpc.NewServer(
		grpc.UnaryInterceptor(grpcgate.UnaryServerInterceptor(g, opts...)),
		grpc.StreamInterceptor(grpcgate.StreamServerInterceptor(g, opts...)))
	testpb.RegisterTestServiceServer(srv, svc)
	healthpb.RegisterHealthServer(srv, health.NewServer())
	go func() { _ = srv.Serve(lis) }()
	conn, err := grpc.NewClient("passthrough:///bufconn",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) }),
		grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = conn.Close()
		srv.Stop()
	})
	return harness{TestServiceClient: testpb.NewTestServiceClient(conn), conn: conn}
}

var ctx = context.Background()

func TestUnaryAllowedHeaders(t *testing.T) {
	rules := grpcgate.WithRules(
		grpcgate.Rule{Limiter: newLimiter(t, "per-method", memstore.New(), 100), Key: grpcgate.Method()},
		grpcgate.Rule{Limiter: newLimiter(t, "per-tenant", memstore.New(), 2), Key: grpcgate.Metadata("X-Tenant")},
	)
	client := start(t, &service{}, newGate(t), rules)

	var header metadata.MD
	callCtx := metadata.AppendToOutgoingContext(ctx, "x-tenant", "acme")
	if _, err := client.EmptyCall(callCtx, &testpb.Empty{}, grpc.Header(&header)); err != nil {
		t.Fatal(err)
	}
	assertMD(t, header, "ratelimit-policy", `"per-method";q=100;w=100, "per-tenant";q=2;w=2`)
	assertMD(t, header, "ratelimit", `"per-tenant";a=1;w=1`)

	if _, err := client.EmptyCall(ctx, &testpb.Empty{}, grpc.Header(&header)); err != nil {
		t.Fatal(err)
	}
	assertMD(t, header, "ratelimit-policy", `"per-method";q=100;w=100`)
}

func assertMD(t *testing.T, md metadata.MD, key, want string) {
	t.Helper()
	if got := md.Get(key); len(got) != 1 || got[0] != want {
		t.Errorf("%s = %q, want %q", key, got, want)
	}
}

func TestUnaryNoRulesNoHeaders(t *testing.T) {
	client := start(t, &service{}, newGate(t))
	var header metadata.MD
	if _, err := client.EmptyCall(ctx, &testpb.Empty{}, grpc.Header(&header)); err != nil {
		t.Fatal(err)
	}
	if len(header.Get("ratelimit")) != 0 {
		t.Fatalf("unexpected headers %v", header)
	}
}

func retryDelay(t *testing.T, st *status.Status) time.Duration {
	t.Helper()
	for _, d := range st.Details() {
		if ri, ok := d.(*errdetails.RetryInfo); ok {
			return ri.GetRetryDelay().AsDuration()
		}
	}
	t.Fatalf("no RetryInfo in %v", st.Details())
	return 0
}

func TestUnaryRateLimited(t *testing.T) {
	rules := grpcgate.WithRules(grpcgate.Rule{Limiter: newLimiter(t, "per-user", memstore.New(), 1), Key: grpcgate.Metadata("x-user")})
	client := start(t, &service{}, newGate(t), rules)
	callCtx := metadata.AppendToOutgoingContext(ctx, "x-user", "secret-user-id")
	_, _ = client.EmptyCall(callCtx, &testpb.Empty{})
	_, err := client.EmptyCall(callCtx, &testpb.Empty{})
	st := status.Convert(err)
	if st.Code() != codes.ResourceExhausted {
		t.Fatalf("code %v, want ResourceExhausted", st.Code())
	}
	var qf *errdetails.QuotaFailure
	for _, d := range st.Details() {
		if v, ok := d.(*errdetails.QuotaFailure); ok {
			qf = v
		}
	}
	if qf == nil || len(qf.GetViolations()) != 1 || qf.GetViolations()[0].GetSubject() != "per-user" {
		t.Fatalf("QuotaFailure %v", qf)
	}
	if d := retryDelay(t, st); d <= 0 || d > time.Second {
		t.Fatalf("RetryInfo %v", d)
	}
}

func TestUnaryOverloaded(t *testing.T) {
	s := newShedder(t, clepsydra.Fixed(1))
	held, _ := s.Acquire(clepsydra.PriorityCritical)
	defer held.Done(clepsydra.SignalIgnored)
	client := start(t, &service{}, newGate(t, clepsydra.WithShedder(s)))

	var trailer metadata.MD
	_, err := client.EmptyCall(ctx, &testpb.Empty{}, grpc.Trailer(&trailer))
	st := status.Convert(err)
	if st.Code() != codes.Unavailable {
		t.Fatalf("code %v, want Unavailable", st.Code())
	}
	d := retryDelay(t, st)
	if d < time.Second || d >= 2*time.Second {
		t.Fatalf("RetryInfo %v outside [1s, 2s)", d)
	}
	pushback := trailer.Get("grpc-retry-pushback-ms")
	if len(pushback) != 1 || pushback[0] != strconv.FormatInt(d.Milliseconds(), 10) {
		t.Fatalf("pushback %q, want %d", pushback, d.Milliseconds())
	}

	if _, err := healthpb.NewHealthClient(client.conn).Check(ctx, &healthpb.HealthCheckRequest{}); err != nil {
		t.Fatalf("health check must be exempt: %v", err)
	}
}

func TestUnaryStoreUnavailable(t *testing.T) {
	fs := clepsydratest.NewFaultStore(memstore.New())
	fs.FailNext(1, errors.New("down"))
	l := newLimiter(t, "per-user", fs, 5, clepsydra.WithFailPolicy(clepsydra.FailClosed()))
	client := start(t, &service{}, newGate(t), grpcgate.WithRules(grpcgate.Rule{Limiter: l, Key: grpcgate.Method()}))
	_, err := client.EmptyCall(ctx, &testpb.Empty{})
	st := status.Convert(err)
	if st.Code() != codes.Unavailable || retryDelay(t, st) != time.Second {
		t.Fatalf("got %v", st)
	}
}

func TestExemptAndPriority(t *testing.T) {
	s := newShedder(t, clepsydra.Fixed(10))
	var held []clepsydra.Token
	for range 9 {
		tok, _ := s.Acquire(clepsydra.PriorityCritical)
		held = append(held, tok)
	}
	defer func() {
		for _, tok := range held {
			tok.Done(clepsydra.SignalIgnored)
		}
	}()
	client := start(t, &service{}, newGate(t, clepsydra.WithShedder(s)),
		grpcgate.WithPriority(func(ctx context.Context, _ string) clepsydra.Priority {
			if md, _ := metadata.FromIncomingContext(ctx); len(md.Get("critical")) > 0 {
				return clepsydra.PriorityCritical
			}
			return clepsydra.PriorityDefault
		}),
		grpcgate.WithExempt(func(ctx context.Context, _ string) bool {
			md, _ := metadata.FromIncomingContext(ctx)
			return len(md.Get("exempt")) > 0
		}))

	if _, err := client.EmptyCall(ctx, &testpb.Empty{}); status.Code(err) != codes.Unavailable {
		t.Fatalf("default at 90%%: %v, want Unavailable", err)
	}
	if _, err := client.EmptyCall(metadata.AppendToOutgoingContext(ctx, "critical", "1"), &testpb.Empty{}); err != nil {
		t.Fatalf("critical at 90%%: %v", err)
	}
	if _, err := client.EmptyCall(metadata.AppendToOutgoingContext(ctx, "exempt", "1"), &testpb.Empty{}); err != nil {
		t.Fatalf("exempt: %v", err)
	}
}

func TestUnarySignals(t *testing.T) {
	tests := []struct {
		err              error
		samples, dropped int
	}{
		{nil, 1, 0},
		{status.Error(codes.NotFound, "x"), 1, 0},
		{status.Error(codes.Unavailable, "x"), 0, 1},
		{status.Error(codes.Canceled, "x"), 0, 0},
	}
	for _, tt := range tests {
		l := &recordLimit{}
		client := start(t, &service{err: tt.err}, newGate(t, clepsydra.WithShedder(newShedder(t, l))))
		_, _ = client.EmptyCall(ctx, &testpb.Empty{})
		if samples, dropped := l.totals(); samples != tt.samples || dropped != tt.dropped {
			t.Errorf("%v: samples %d dropped %d, want %d and %d", tt.err, samples, dropped, tt.samples, tt.dropped)
		}
	}
}

func TestUnaryPanicReportsDropped(t *testing.T) {
	l := &recordLimit{}
	s := newShedder(t, l)
	interceptor := grpcgate.UnaryServerInterceptor(newGate(t, clepsydra.WithShedder(s)))
	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("panic was swallowed")
			}
		}()
		_, _ = interceptor(ctx, nil, &grpc.UnaryServerInfo{FullMethod: emptyCall}, func(context.Context, any) (any, error) { panic("boom") })
	}()
	if _, dropped := l.totals(); dropped != 1 || s.InFlight() != 0 {
		t.Fatalf("dropped %d in flight %d", dropped, s.InFlight())
	}
}

func TestStream(t *testing.T) {
	l := &recordLimit{}
	s := newShedder(t, l)
	svc := &service{release: make(chan struct{})}
	limiter := newLimiter(t, "per-method", memstore.New(), 10)
	client := start(t, svc, newGate(t, clepsydra.WithShedder(s)),
		grpcgate.WithRules(grpcgate.Rule{Limiter: limiter, Key: grpcgate.Method(), Cost: func(context.Context, string) int64 { return 3 }}))

	stream, err := client.FullDuplexCall(ctx)
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for s.InFlight() != 1 {
		if time.Now().After(deadline) {
			t.Fatal("stream never took a shedder slot")
		}
		time.Sleep(time.Millisecond)
	}
	close(svc.release)
	if err := stream.Send(&testpb.StreamingOutputCallRequest{}); err != nil {
		t.Fatal(err)
	}
	if _, err := stream.Recv(); err != nil {
		t.Fatal(err)
	}
	header, err := stream.Header()
	if err != nil {
		t.Fatal(err)
	}
	assertMD(t, header, "ratelimit", `"per-method";a=7;w=1`)
	_ = stream.CloseSend()
	if _, err := stream.Recv(); !errors.Is(err, io.EOF) {
		t.Fatalf("stream end: %v", err)
	}
	if samples, dropped := l.totals(); samples != 0 || dropped != 0 || s.InFlight() != 0 {
		t.Fatalf("samples %d dropped %d in flight %d: a finished stream must report Ignored", samples, dropped, s.InFlight())
	}
}

func TestStreamOverloadErrorReportsDropped(t *testing.T) {
	l := &recordLimit{}
	client := start(t, &service{err: status.Error(codes.Unavailable, "busy")}, newGate(t, clepsydra.WithShedder(newShedder(t, l))))
	stream, err := client.FullDuplexCall(ctx)
	if err != nil {
		t.Fatal(err)
	}
	_ = stream.CloseSend()
	if _, err := stream.Recv(); status.Code(err) != codes.Unavailable {
		t.Fatalf("got %v", err)
	}
	if _, dropped := l.totals(); dropped != 1 {
		t.Fatalf("dropped %d, want 1", dropped)
	}
}

func TestStreamRejected(t *testing.T) {
	s := newShedder(t, clepsydra.Fixed(1))
	held, _ := s.Acquire(clepsydra.PriorityCritical)
	defer held.Done(clepsydra.SignalIgnored)
	client := start(t, &service{}, newGate(t, clepsydra.WithShedder(s)))
	stream, err := client.FullDuplexCall(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := stream.Recv(); status.Code(err) != codes.Unavailable {
		t.Fatalf("got %v, want Unavailable", err)
	}
	if pushback := stream.Trailer().Get("grpc-retry-pushback-ms"); len(pushback) != 1 {
		t.Fatalf("trailer %v", stream.Trailer())
	}
}

func TestStreamPanicReportsDropped(t *testing.T) {
	l := &recordLimit{}
	s := newShedder(t, l)
	interceptor := grpcgate.StreamServerInterceptor(newGate(t, clepsydra.WithShedder(s)))
	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("panic was swallowed")
			}
		}()
		_ = interceptor(nil, fakeStream{}, &grpc.StreamServerInfo{FullMethod: duplexCall}, func(any, grpc.ServerStream) error { panic("boom") })
	}()
	if _, dropped := l.totals(); dropped != 1 {
		t.Fatalf("dropped %d, want 1", dropped)
	}
}

func TestStreamExempt(t *testing.T) {
	interceptor := grpcgate.StreamServerInterceptor(newGate(t, clepsydra.WithShedder(newShedder(t, clepsydra.Fixed(1)))))
	called := false
	err := interceptor(nil, fakeStream{}, &grpc.StreamServerInfo{FullMethod: "/grpc.health.v1.Health/Watch"}, func(any, grpc.ServerStream) error {
		called = true
		return nil
	})
	if err != nil || !called {
		t.Fatalf("health watch must bypass admission: %v %v", err, called)
	}
}

type fakeStream struct{ grpc.ServerStream }

func (fakeStream) Context() context.Context { return context.Background() }

func TestDefaultClassifier(t *testing.T) {
	tests := map[error]clepsydra.Signal{
		nil:                                       clepsydra.SignalSuccess,
		errors.New("plain"):                       clepsydra.SignalSuccess,
		status.Error(codes.InvalidArgument, ""):   clepsydra.SignalSuccess,
		status.Error(codes.DeadlineExceeded, ""):  clepsydra.SignalDropped,
		status.Error(codes.Unavailable, ""):       clepsydra.SignalDropped,
		status.Error(codes.ResourceExhausted, ""): clepsydra.SignalDropped,
		status.Error(codes.Canceled, ""):          clepsydra.SignalIgnored,
		context.Canceled:                          clepsydra.SignalIgnored,
		context.DeadlineExceeded:                  clepsydra.SignalDropped,
	}
	for err, want := range tests {
		if got := grpcgate.DefaultClassifier(err); got != want {
			t.Errorf("%v: got %v, want %v", err, got, want)
		}
	}
}

func TestCustomClassifier(t *testing.T) {
	l := &recordLimit{}
	client := start(t, &service{err: status.Error(codes.Internal, "x")}, newGate(t, clepsydra.WithShedder(newShedder(t, l))),
		grpcgate.WithClassifier(func(err error) clepsydra.Signal {
			if status.Code(err) == codes.Internal {
				return clepsydra.SignalDropped
			}
			return clepsydra.SignalSuccess
		}))
	_, _ = client.EmptyCall(ctx, &testpb.Empty{})
	if _, dropped := l.totals(); dropped != 1 {
		t.Fatalf("dropped %d, want 1", dropped)
	}
}
