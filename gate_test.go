// SPDX-License-Identifier: Apache-2.0

package clepsydra_test

import (
	"context"
	"testing"

	"github.com/faiqunnabil/clepsydra"
	"github.com/faiqunnabil/clepsydra/clepsydratest"
	"github.com/faiqunnabil/clepsydra/memstore"
)

func mustGate(t testing.TB, opts ...clepsydra.GateOption) *clepsydra.Gate {
	t.Helper()
	g, err := clepsydra.NewGate(opts...)
	if err != nil {
		t.Fatal(err)
	}
	return g
}

func namedLimiter(t testing.TB, name string, s clepsydra.Store, burst int64) *clepsydra.Limiter {
	t.Helper()
	l, err := clepsydra.NewLimiter(name, s, clepsydra.Quota{Rate: clepsydra.PerHour(1), Burst: burst})
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func remaining(t *testing.T, l *clepsydra.Limiter, key string) int64 {
	t.Helper()
	d, err := l.Peek(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	return d.Remaining
}

func TestGateNoChecks(t *testing.T) {
	a, d := mustGate(t).Admit(ctx, clepsydra.PriorityDefault)
	if d.Outcome != clepsydra.OutcomeAllowed {
		t.Fatalf("outcome %v, want allowed", d.Outcome)
	}
	a.Done(clepsydra.SignalSuccess)
}

func TestGateSkipsNilLimiter(t *testing.T) {
	l := namedLimiter(t, "user", memstore.New(), 2)
	_, d := mustGate(t).Admit(ctx, clepsydra.PriorityDefault, clepsydra.Check{Key: "x"}, clepsydra.Check{Limiter: l, Key: "u"})
	if !d.OK() || d.Rule != "user" || d.Remaining != 1 {
		t.Fatalf("got %+v, want allowed by user with remaining 1", d)
	}
}

func TestGateOverloaded(t *testing.T) {
	var events []clepsydra.DecisionEvent
	s := mustShedder(t, clepsydra.Fixed(1))
	g := mustGate(t, clepsydra.WithShedder(s),
		clepsydra.WithGateHooks(&clepsydra.Hooks{OnDecision: func(_ context.Context, e clepsydra.DecisionEvent) { events = append(events, e) }}))
	l := namedLimiter(t, "user", memstore.New(), 5)
	check := clepsydra.Check{Limiter: l, Key: "u"}

	first, d := g.Admit(ctx, clepsydra.PriorityDefault, check)
	if !d.OK() {
		t.Fatalf("first: %+v", d)
	}
	_, d = g.Admit(ctx, clepsydra.PriorityDefault, check)
	if d.Outcome != clepsydra.OutcomeOverloaded {
		t.Fatalf("second: outcome %v, want overloaded", d.Outcome)
	}
	if len(events) != 1 || events[0].Outcome != clepsydra.OutcomeOverloaded || events[0].Rule != "" {
		t.Fatalf("events %+v, want one overloaded event without rule", events)
	}
	if got := remaining(t, l, "u"); got != 4 {
		t.Fatalf("shed request consumed quota: remaining %d, want 4", got)
	}
	first.Done(clepsydra.SignalSuccess)
	if s.InFlight() != 0 {
		t.Fatalf("in flight %d after Done", s.InFlight())
	}
}

func TestGateDenyReleasesShedderSlot(t *testing.T) {
	s := mustShedder(t, clepsydra.Fixed(10))
	g := mustGate(t, clepsydra.WithShedder(s))
	check := clepsydra.Check{Limiter: namedLimiter(t, "user", memstore.New(), 1), Key: "u"}
	a, _ := g.Admit(ctx, clepsydra.PriorityDefault, check)
	a.Done(clepsydra.SignalSuccess)
	if _, d := g.Admit(ctx, clepsydra.PriorityDefault, check); d.Outcome != clepsydra.OutcomeRateLimited {
		t.Fatalf("outcome %v, want denied", d.Outcome)
	}
	if s.InFlight() != 0 {
		t.Fatalf("in flight %d after deny", s.InFlight())
	}
}

func TestGateRefundOnDeny(t *testing.T) {
	for _, refund := range []bool{true, false} {
		ip := namedLimiter(t, "ip", memstore.New(), 3)
		user := namedLimiter(t, "user", memstore.New(), 1)
		g := mustGate(t, clepsydra.WithRefundOnDeny(refund))
		checks := []clepsydra.Check{{Limiter: ip, Key: "1.2.3.4"}, {Limiter: user, Key: "u"}}

		if _, d := g.Admit(ctx, clepsydra.PriorityDefault, checks...); !d.OK() {
			t.Fatalf("first: %+v", d)
		}
		_, d := g.Admit(ctx, clepsydra.PriorityDefault, checks...)
		if d.OK() || d.Rule != "user" {
			t.Fatalf("second: got %+v, want denied by user", d)
		}
		want := int64(1)
		if refund {
			want = 2
		}
		if got := remaining(t, ip, "1.2.3.4"); got != want {
			t.Fatalf("refund=%v: ip remaining %d, want %d", refund, got, want)
		}
	}
}

func TestGateRefundThroughBlockingStore(t *testing.T) {
	ip := namedLimiter(t, "ip", clepsydratest.NewFaultStore(memstore.New()), 3)
	user := namedLimiter(t, "user", memstore.New(), 1)
	checks := []clepsydra.Check{{Limiter: ip, Key: "a"}, {Limiter: user, Key: "u"}}
	g := mustGate(t)
	_, _ = g.Admit(ctx, clepsydra.PriorityDefault, checks...)
	_, _ = g.Admit(ctx, clepsydra.PriorityDefault, checks...)
	if got := remaining(t, ip, "a"); got != 2 {
		t.Fatalf("ip remaining %d, want 2", got)
	}
}

func TestGateSkipsRefundWithoutRefunder(t *testing.T) {
	ip := namedLimiter(t, "ip", takeOnly{memstore.New()}, 3)
	user := namedLimiter(t, "user", memstore.New(), 1)
	checks := []clepsydra.Check{{Limiter: ip, Key: "a"}, {Limiter: user, Key: "u"}}
	g := mustGate(t)
	_, _ = g.Admit(ctx, clepsydra.PriorityDefault, checks...)
	if _, d := g.Admit(ctx, clepsydra.PriorityDefault, checks...); d.OK() {
		t.Fatalf("got %+v, want denied", d)
	}
	if got := remaining(t, ip, "a"); got != 1 {
		t.Fatalf("ip remaining %d, want 1 when the store cannot refund", got)
	}
}

func TestGateDoesNotRefundDegraded(t *testing.T) {
	fs := clepsydratest.NewFaultStore(memstore.New())
	fs.FailNext(1, errStore)
	ip := namedLimiter(t, "ip", fs, 3)
	user := namedLimiter(t, "user", memstore.New(), 1)
	g := mustGate(t)
	_, _ = g.Admit(ctx, clepsydra.PriorityDefault, clepsydra.Check{Limiter: user, Key: "u"})

	_, d := g.Admit(ctx, clepsydra.PriorityDefault, clepsydra.Check{Limiter: ip, Key: "a"}, clepsydra.Check{Limiter: user, Key: "u"})
	if d.OK() {
		t.Fatalf("got %+v, want denied", d)
	}
	if fs.Calls() != 1 {
		t.Fatalf("store calls %d, want 1: a degraded decision must not be refunded", fs.Calls())
	}
}

func TestGateReturnsStrictestRule(t *testing.T) {
	ip := namedLimiter(t, "ip", memstore.New(), 10)
	user := namedLimiter(t, "user", memstore.New(), 3)
	g := mustGate(t)
	_, d := g.Admit(ctx, clepsydra.PriorityDefault, clepsydra.Check{Limiter: ip, Key: "a"}, clepsydra.Check{Limiter: user, Key: "u"})
	if d.Rule != "user" || d.Remaining != 2 || d.Limit != 3 {
		t.Fatalf("got %+v, want user with 2 of 3 left", d)
	}
	_, d = g.Admit(ctx, clepsydra.PriorityDefault, clepsydra.Check{Limiter: user, Key: "v"}, clepsydra.Check{Limiter: ip, Key: "b"})
	if d.Rule != "user" {
		t.Fatalf("order changed the result: %+v", d)
	}
}

func TestGateCostAndQuotaOverride(t *testing.T) {
	l := namedLimiter(t, "user", memstore.New(), 5)
	g := mustGate(t)
	if _, d := g.Admit(ctx, clepsydra.PriorityDefault, clepsydra.Check{Limiter: l, Key: "c", Cost: 3}); d.Remaining != 2 {
		t.Fatalf("cost 3: remaining %d, want 2", d.Remaining)
	}
	tight := clepsydra.Quota{Rate: clepsydra.PerHour(1), Burst: 1}
	check := clepsydra.Check{Limiter: l, Key: "q", Quota: &tight}
	if _, d := g.Admit(ctx, clepsydra.PriorityDefault, check); !d.OK() || d.Limit != 1 {
		t.Fatalf("override first: %+v", d)
	}
	if _, d := g.Admit(ctx, clepsydra.PriorityDefault, check); d.OK() {
		t.Fatalf("override second: %+v, want denied", d)
	}
}

func TestGateQuotaOverrideRefund(t *testing.T) {
	ip := namedLimiter(t, "ip", memstore.New(), 5)
	user := namedLimiter(t, "user", memstore.New(), 1)
	wide := clepsydra.Quota{Rate: clepsydra.PerMinute(1), Burst: 3}
	g := mustGate(t)
	checks := []clepsydra.Check{{Limiter: ip, Key: "a", Quota: &wide}, {Limiter: user, Key: "u"}}
	_, _ = g.Admit(ctx, clepsydra.PriorityDefault, checks...)
	if _, d := g.Admit(ctx, clepsydra.PriorityDefault, checks...); d.OK() {
		t.Fatalf("second: %+v, want denied by user", d)
	}
	d, err := ip.AllowQuota(ctx, "a", wide, 1)
	if err != nil || !d.OK() || d.Remaining != 1 {
		t.Fatalf("got %+v %v, want remaining 1: the refund must use the override quota", d, err)
	}
}

func TestGateAdmitAllocs(t *testing.T) {
	if debugBuild || raceEnabled {
		t.Skip("allocations are only meaningful in a plain build")
	}
	s := mustShedder(t, clepsydra.Fixed(1000))
	g := mustGate(t, clepsydra.WithShedder(s))
	big := clepsydra.Quota{Rate: clepsydra.PerSecond(1_000_000), Burst: 1 << 30}
	ip, err := clepsydra.NewLimiter("ip", memstore.New(), big)
	if err != nil {
		t.Fatal(err)
	}
	user, err := clepsydra.NewLimiter("user", memstore.New(), big)
	if err != nil {
		t.Fatal(err)
	}
	checks := []clepsydra.Check{{Limiter: ip, Key: "1.2.3.4"}, {Limiter: user, Key: "u"}}
	a, _ := g.Admit(ctx, clepsydra.PriorityDefault, checks...)
	a.Done(clepsydra.SignalSuccess)
	if n := testing.AllocsPerRun(1000, func() {
		a, _ := g.Admit(ctx, clepsydra.PriorityDefault, checks...)
		a.Done(clepsydra.SignalSuccess)
	}); n != 0 {
		t.Fatalf("Admit allocates %v times per call", n)
	}
}

func BenchmarkGateAdmit(b *testing.B) {
	s, err := clepsydra.NewShedder(clepsydra.Fixed(1000))
	if err != nil {
		b.Fatal(err)
	}
	g := mustGate(b, clepsydra.WithShedder(s))
	big := clepsydra.Quota{Rate: clepsydra.PerSecond(1_000_000), Burst: 1 << 30}
	ip, _ := clepsydra.NewLimiter("ip", memstore.New(), big)
	user, _ := clepsydra.NewLimiter("user", memstore.New(), big)
	checks := []clepsydra.Check{{Limiter: ip, Key: "1.2.3.4"}, {Limiter: user, Key: "u"}}
	b.ReportAllocs()
	for b.Loop() {
		a, _ := g.Admit(ctx, clepsydra.PriorityDefault, checks...)
		a.Done(clepsydra.SignalSuccess)
	}
}
