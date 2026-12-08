// SPDX-License-Identifier: Apache-2.0

package httpgate_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/faiqunnabil/clepsydra"
	"github.com/faiqunnabil/clepsydra/clepsydratest"
	"github.com/faiqunnabil/clepsydra/httpgate"
	"github.com/faiqunnabil/clepsydra/memstore"
)

func newLimiter(t testing.TB, name string, burst int64) *clepsydra.Limiter {
	t.Helper()
	return newLimiterOn(t, name, memstore.New(), burst)
}

func newLimiterOn(t testing.TB, name string, s clepsydra.Store, burst int64, opts ...clepsydra.LimiterOption) *clepsydra.Limiter {
	t.Helper()
	l, err := clepsydra.NewLimiter(name, s, clepsydra.Quota{Rate: clepsydra.PerMinute(60), Burst: burst}, opts...)
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func newGate(t testing.TB, opts ...clepsydra.GateOption) *clepsydra.Gate {
	t.Helper()
	g, err := clepsydra.NewGate(opts...)
	if err != nil {
		t.Fatal(err)
	}
	return g
}

func newShedder(t testing.TB, n int) *clepsydra.Shedder {
	t.Helper()
	s, err := clepsydra.NewShedder(clepsydra.Fixed(n))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

var ok = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") })

func serve(h http.Handler, r *http.Request) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	return rec
}

func TestMiddlewareAllowedHeaders(t *testing.T) {
	perIP := newLimiter(t, "per-ip", 100)
	perUser := newLimiter(t, "per-user", 2)
	h := httpgate.Middleware(newGate(t), httpgate.WithRules(
		httpgate.Rule{Limiter: perIP, Key: httpgate.Static("ip")},
		httpgate.Rule{Limiter: perUser, Key: httpgate.Header("X-User")},
	))(ok)

	rec := serve(h, request("1.2.3.4:1", "X-User", "alice"))
	if rec.Code != http.StatusOK || rec.Body.String() != "ok" {
		t.Fatalf("status %d body %q", rec.Code, rec.Body)
	}
	assertHeader(t, rec.Header(), "Ratelimit-Policy", `"per-ip";q=100;w=100, "per-user";q=2;w=2`)
	assertHeader(t, rec.Header(), "Ratelimit", `"per-user";a=1;w=1`)

	rec = serve(h, request("1.2.3.4:1"))
	assertHeader(t, rec.Header(), "Ratelimit-Policy", `"per-ip";q=100;w=100`)
	assertHeader(t, rec.Header(), "Ratelimit", `"per-ip";a=98;w=1`)
}

func assertHeader(t *testing.T, h http.Header, name, want string) {
	t.Helper()
	if got := h.Get(name); got != want {
		t.Errorf("%s = %q, want %q", name, got, want)
	}
}

func TestMiddlewareNoRulesWritesNoHeaders(t *testing.T) {
	rec := serve(httpgate.Middleware(newGate(t))(ok), request("1.2.3.4:1"))
	if rec.Code != http.StatusOK || rec.Header().Get("Ratelimit") != "" {
		t.Fatalf("status %d headers %v", rec.Code, rec.Header())
	}
}

func decodeProblem(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	if ct := rec.Header().Get("Content-Type"); ct != "application/problem+json" {
		t.Fatalf("Content-Type %q", ct)
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	return body
}

func TestMiddlewareRateLimited(t *testing.T) {
	called := 0
	h := httpgate.Middleware(newGate(t), httpgate.WithRules(
		httpgate.Rule{Limiter: newLimiter(t, "per-user", 1), Key: httpgate.Static("u")},
	))(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called++ }))

	serve(h, request("1.2.3.4:1"))
	rec := serve(h, request("1.2.3.4:1"))
	if rec.Code != http.StatusTooManyRequests || called != 1 {
		t.Fatalf("status %d, handler called %d times", rec.Code, called)
	}
	assertHeader(t, rec.Header(), "Retry-After", "1")
	assertHeader(t, rec.Header(), "Ratelimit-Policy", `"per-user";q=1;w=1`)
	assertHeader(t, rec.Header(), "Ratelimit", `"per-user";a=0;w=1`)
	assertHeader(t, rec.Header(), "Cache-Control", "no-store")
	body := decodeProblem(t, rec)
	if body["type"] != "https://iana.org/assignments/http-problem-types#quota-exceeded" || body["status"] != float64(429) {
		t.Fatalf("body %v", body)
	}
	if vp, _ := body["violated-policies"].([]any); len(vp) != 1 || vp[0] != "per-user" {
		t.Fatalf("violated-policies %v", body["violated-policies"])
	}
}

func TestMiddlewareOverloaded(t *testing.T) {
	s := newShedder(t, 1)
	held, _ := s.Acquire(clepsydra.PriorityCritical)
	defer held.Done(clepsydra.SignalIgnored)
	limiter := newLimiter(t, "per-user", 5)
	rules := httpgate.WithRules(httpgate.Rule{Limiter: limiter, Key: httpgate.Static("u")})

	h := httpgate.Middleware(newGate(t, clepsydra.WithShedder(s)), rules)(ok)
	for range 20 {
		rec := serve(h, request("1.2.3.4:1"))
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("status %d, want 503", rec.Code)
		}
		if ra, _ := strconv.Atoi(rec.Header().Get("Retry-After")); ra < 1 || ra > 2 {
			t.Fatalf("Retry-After %q outside [1, 2]", rec.Header().Get("Retry-After"))
		}
		if rec.Header().Get("Ratelimit") != "" {
			t.Fatal("overload must not carry RateLimit headers")
		}
		if body := decodeProblem(t, rec); body["type"] != "https://iana.org/assignments/http-problem-types#temporary-reduced-capacity" {
			t.Fatalf("body %v", body)
		}
	}
	if d, _ := limiter.Peek(context.Background(), "u"); d.Remaining != 5 {
		t.Fatalf("shed requests consumed quota: remaining %d", d.Remaining)
	}

	fixed := httpgate.Middleware(newGate(t, clepsydra.WithShedder(s)), httpgate.WithOverloadRetryAfter(3*time.Second, 0))(ok)
	assertHeader(t, serve(fixed, request("1.2.3.4:1")).Header(), "Retry-After", "3")
}

func TestMiddlewareStoreUnavailable(t *testing.T) {
	fs := clepsydratest.NewFaultStore(memstore.New())
	fs.FailNext(1, errors.New("down"))
	l := newLimiterOn(t, "per-user", fs, 5, clepsydra.WithFailPolicy(clepsydra.FailClosed()))
	h := httpgate.Middleware(newGate(t), httpgate.WithRules(httpgate.Rule{Limiter: l, Key: httpgate.Static("u")}))(ok)
	rec := serve(h, request("1.2.3.4:1"))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status %d, want 503", rec.Code)
	}
	assertHeader(t, rec.Header(), "Retry-After", "1")
	decodeProblem(t, rec)
}

func TestMiddlewareDeniedHandler(t *testing.T) {
	var got clepsydra.Decision
	h := httpgate.Middleware(newGate(t),
		httpgate.WithRules(httpgate.Rule{Limiter: newLimiter(t, "per-user", 1), Key: httpgate.Static("u")}),
		httpgate.WithDeniedHandler(func(w http.ResponseWriter, _ *http.Request, d clepsydra.Decision) {
			got = d
			if w.Header().Get("Retry-After") == "" || w.Header().Get("Ratelimit") == "" {
				t.Error("headers must be set before the denied handler runs")
			}
			w.WriteHeader(http.StatusTeapot)
		}))(ok)
	serve(h, request("1.2.3.4:1"))
	if rec := serve(h, request("1.2.3.4:1")); rec.Code != http.StatusTeapot || got.Rule != "per-user" {
		t.Fatalf("status %d decision %+v", rec.Code, got)
	}
}

func TestMiddlewareExempt(t *testing.T) {
	l := newLimiter(t, "per-user", 1)
	h := httpgate.Middleware(newGate(t),
		httpgate.WithRules(httpgate.Rule{Limiter: l, Key: httpgate.Static("u")}),
		httpgate.WithExempt(func(r *http.Request) bool { return r.URL.Path == "/healthz" }))(ok)
	for range 3 {
		if rec := serve(h, httptest.NewRequest(http.MethodGet, "/healthz", nil)); rec.Code != http.StatusOK || rec.Header().Get("Ratelimit") != "" {
			t.Fatalf("exempt request: status %d headers %v", rec.Code, rec.Header())
		}
	}
	if d, _ := l.Peek(context.Background(), "u"); d.Remaining != 1 {
		t.Fatal("exempt requests consumed quota")
	}
}

func TestMiddlewarePriority(t *testing.T) {
	s := newShedder(t, 10)
	var held []clepsydra.Token
	for range 7 {
		tok, _ := s.Acquire(clepsydra.PriorityCritical)
		held = append(held, tok)
	}
	defer func() {
		for _, tok := range held {
			tok.Done(clepsydra.SignalIgnored)
		}
	}()
	h := httpgate.Middleware(newGate(t, clepsydra.WithShedder(s)), httpgate.WithPriority(func(r *http.Request) clepsydra.Priority {
		if r.URL.Path == "/batch" {
			return clepsydra.PrioritySheddable
		}
		return clepsydra.PriorityDefault
	}))(ok)
	if rec := serve(h, httptest.NewRequest(http.MethodGet, "/batch", nil)); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("sheddable at 70%%: status %d, want 503", rec.Code)
	}
	if rec := serve(h, httptest.NewRequest(http.MethodGet, "/api", nil)); rec.Code != http.StatusOK {
		t.Fatalf("default at 70%%: status %d, want 200", rec.Code)
	}
}

func TestMiddlewareRuleOptions(t *testing.T) {
	l := newLimiter(t, "per-tenant", 10)
	pro := clepsydra.Quota{Rate: clepsydra.PerMinute(600), Burst: 100}
	h := httpgate.Middleware(newGate(t), httpgate.WithRules(httpgate.Rule{
		Limiter: l,
		Key:     httpgate.Header("X-Tenant"),
		Cost: func(r *http.Request) int64 {
			if r.Method == http.MethodPost {
				return 5
			}
			return 1
		},
		Quota: func(_ *http.Request, key string) (clepsydra.Quota, bool) { return pro, key == "pro" },
	}))(ok)

	rec := serve(h, httptest.NewRequest(http.MethodPost, "/", nil))
	if rec.Header().Get("Ratelimit") != "" {
		t.Fatal("skipped rule must not write headers")
	}
	post := httptest.NewRequest(http.MethodPost, "/", nil)
	post.Header.Set("X-Tenant", "free")
	assertHeader(t, serve(h, post).Header(), "Ratelimit", `"per-tenant";a=5;w=1`)
	get := httptest.NewRequest(http.MethodGet, "/", nil)
	get.Header.Set("X-Tenant", "pro")
	rec = serve(h, get)
	assertHeader(t, rec.Header(), "Ratelimit-Policy", `"per-tenant";q=100;w=10`)
	assertHeader(t, rec.Header(), "Ratelimit", `"per-tenant";a=99;w=1`)
}

func TestMiddlewareManyRules(t *testing.T) {
	var rules []httpgate.Rule
	for i := range 10 {
		rules = append(rules, httpgate.Rule{Limiter: newLimiter(t, "r"+strconv.Itoa(i), int64(20+i)), Key: httpgate.Static("k")})
	}
	rec := serve(httpgate.Middleware(newGate(t), httpgate.WithRules(rules...))(ok), request("1.2.3.4:1"))
	if n := strings.Count(rec.Header().Get("Ratelimit-Policy"), ";q="); n != 10 {
		t.Fatalf("policy lists %d rules, want 10", n)
	}
	assertHeader(t, rec.Header(), "Ratelimit", `"r0";a=19;w=1`)
}

func TestMiddlewareHeaderFormats(t *testing.T) {
	for _, tt := range []struct {
		f            httpgate.HeaderFormat
		ietf, legacy bool
	}{
		{httpgate.HeaderIETF, true, false},
		{httpgate.HeaderLegacy, false, true},
		{httpgate.HeaderBoth, true, true},
		{httpgate.HeaderNone, false, false},
	} {
		h := httpgate.Middleware(newGate(t), httpgate.WithHeaderFormat(tt.f),
			httpgate.WithRules(httpgate.Rule{Limiter: newLimiter(t, "r", 5), Key: httpgate.Static("k")}))(ok)
		rec := serve(h, request("1.2.3.4:1"))
		if got := rec.Header().Get("Ratelimit") != ""; got != tt.ietf {
			t.Errorf("format %d: IETF headers present = %v", tt.f, got)
		}
		if got := rec.Header().Get("X-Ratelimit-Remaining") != ""; got != tt.legacy {
			t.Errorf("format %d: legacy headers present = %v", tt.f, got)
		}
	}
}

type signalCapture struct {
	status   int
	panicked bool
	calls    int
}

func (c *signalCapture) classify(r *http.Request, status int, panicked bool) clepsydra.Signal {
	c.status, c.panicked = status, panicked
	c.calls++
	return httpgate.DefaultClassifier(r, status, panicked)
}

func TestMiddlewareClassifier(t *testing.T) {
	tests := []struct {
		name    string
		handler http.HandlerFunc
		status  int
		panics  bool
	}{
		{"implicit 200", func(http.ResponseWriter, *http.Request) {}, 200, false},
		{"write", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("x")) }, 200, false},
		{"explicit 503", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(503) }, 503, false},
		{"informational then final", func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusEarlyHints)
			w.WriteHeader(http.StatusCreated)
			w.WriteHeader(http.StatusAccepted)
		}, 201, false},
		{"flush", func(w http.ResponseWriter, _ *http.Request) { w.(http.Flusher).Flush() }, 200, false},
		{"panic", func(http.ResponseWriter, *http.Request) { panic("boom") }, 200, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newShedder(t, 10)
			var c signalCapture
			h := httpgate.Middleware(newGate(t, clepsydra.WithShedder(s)), httpgate.WithClassifier(c.classify))(tt.handler)
			func() {
				defer func() {
					if p := recover(); (p != nil) != tt.panics {
						t.Fatalf("recovered %v, want panic %v", p, tt.panics)
					}
				}()
				serve(h, request("1.2.3.4:1"))
			}()
			if c.calls != 1 || c.status != tt.status || c.panicked != tt.panics {
				t.Fatalf("classifier saw %+v, want status %d panicked %v", c, tt.status, tt.panics)
			}
			if s.InFlight() != 0 {
				t.Fatalf("in flight %d after request", s.InFlight())
			}
		})
	}
}

func TestDefaultClassifier(t *testing.T) {
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	live := httptest.NewRequest(http.MethodGet, "/", nil)
	gone := live.WithContext(canceled)
	tests := []struct {
		r        *http.Request
		status   int
		panicked bool
		want     clepsydra.Signal
	}{
		{live, 200, false, clepsydra.SignalSuccess},
		{live, 500, false, clepsydra.SignalSuccess},
		{live, 503, false, clepsydra.SignalDropped},
		{live, 504, false, clepsydra.SignalDropped},
		{live, 200, true, clepsydra.SignalDropped},
		{gone, 200, false, clepsydra.SignalIgnored},
		{gone, 200, true, clepsydra.SignalDropped},
	}
	for _, tt := range tests {
		if got := httpgate.DefaultClassifier(tt.r, tt.status, tt.panicked); got != tt.want {
			t.Errorf("status %d panicked %v canceled %v: got %v, want %v", tt.status, tt.panicked, tt.r.Context().Err() != nil, got, tt.want)
		}
	}
}

func gated(t *testing.T, h http.Handler) *httptest.Server {
	t.Helper()
	g := newGate(t, clepsydra.WithShedder(newShedder(t, 10)))
	srv := httptest.NewServer(httpgate.Middleware(g, httpgate.WithRules(
		httpgate.Rule{Limiter: newLimiter(t, "r", 100), Key: httpgate.Static("k")}))(h))
	t.Cleanup(srv.Close)
	return srv
}

func TestWriterServerSentEvents(t *testing.T) {
	release := make(chan struct{})
	srv := gated(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: first\n\n")
		w.(http.Flusher).Flush()
		<-release
		_, _ = io.WriteString(w, "data: second\n\n")
	}))
	defer close(release)
	resp, err := http.Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	line, err := bufio.NewReader(resp.Body).ReadString('\n')
	if err != nil || line != "data: first\n" {
		t.Fatalf("first event %q, %v: flush did not reach the client", line, err)
	}
	if resp.Header.Get("Ratelimit") == "" {
		t.Fatal("missing RateLimit header on streamed response")
	}
}

func TestWriterHijack(t *testing.T) {
	for _, viaController := range []bool{false, true} {
		srv := gated(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			var conn net.Conn
			var err error
			if viaController {
				conn, _, err = http.NewResponseController(w).Hijack()
			} else {
				conn, _, err = w.(http.Hijacker).Hijack()
			}
			if err != nil {
				t.Error(err)
				return
			}
			defer func() { _ = conn.Close() }()
			_, _ = io.WriteString(conn, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: test\r\nConnection: Upgrade\r\n\r\nhello")
		}))
		conn, err := net.Dial("tcp", strings.TrimPrefix(srv.URL, "http://"))
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.WriteString(conn, "GET / HTTP/1.1\r\nHost: x\r\nUpgrade: test\r\nConnection: Upgrade\r\n\r\n")
		got, _ := io.ReadAll(conn)
		_ = conn.Close()
		if !bytes.HasPrefix(got, []byte("HTTP/1.1 101")) || !bytes.HasSuffix(got, []byte("hello")) {
			t.Fatalf("viaController=%v: got %q", viaController, got)
		}
	}
}

func TestWriterHijackUnsupported(t *testing.T) {
	h := httpgate.Middleware(newGate(t))(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if _, _, err := w.(http.Hijacker).Hijack(); err == nil {
			t.Error("hijacking a recorder must fail")
		}
	}))
	serve(h, request("1.2.3.4:1"))
}

func TestWriterLargeCopy(t *testing.T) {
	payload := bytes.Repeat([]byte("0123456789abcdef"), 1<<16)
	handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.Copy(w, struct{ io.Reader }{bytes.NewReader(payload)})
	})
	resp, err := http.Get(gated(t, handler).URL)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if !bytes.Equal(got, payload) {
		t.Fatalf("got %d bytes, want %d", len(got), len(payload))
	}
	if rec := serve(httpgate.Middleware(newGate(t))(handler), request("1.2.3.4:1")); !bytes.Equal(rec.Body.Bytes(), payload) {
		t.Fatalf("recorder got %d bytes, want %d", rec.Body.Len(), len(payload))
	}
}

func TestWriterResponseController(t *testing.T) {
	srv := gated(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if err := http.NewResponseController(w).SetWriteDeadline(time.Now().Add(time.Minute)); err != nil {
			t.Errorf("SetWriteDeadline through the wrapper: %v", err)
		}
	}))
	resp, err := http.Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
}

type discardWriter struct{ h http.Header }

func (d *discardWriter) Header() http.Header         { return d.h }
func (d *discardWriter) Write(b []byte) (int, error) { return len(b), nil }
func (d *discardWriter) WriteHeader(int)             {}

type benchFixture struct {
	h     http.Handler
	r     *http.Request
	w     *discardWriter
	gate  *clepsydra.Gate
	check clepsydra.Check
}

func benchSetup(tb testing.TB) benchFixture {
	big := clepsydra.Quota{Rate: clepsydra.PerSecond(1_000_000), Burst: 1 << 30}
	perIP, err := clepsydra.NewLimiter("per-ip", memstore.New(), big)
	if err != nil {
		tb.Fatal(err)
	}
	g := newGate(tb, clepsydra.WithShedder(newShedder(tb, 1000)))
	h := httpgate.Middleware(g, httpgate.WithRules(httpgate.Rule{Limiter: perIP, Key: httpgate.Static("k")}))(
		http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	return benchFixture{h: h, r: request("203.0.113.9:4000"), w: &discardWriter{h: http.Header{}}, gate: g, check: clepsydra.Check{Limiter: perIP, Key: "k"}}
}

// TestMiddlewareAllocs measures allocations on top of Gate.Admit itself,
// which allocates in the clepsydradebug and race builds.
func TestMiddlewareAllocs(t *testing.T) {
	f := benchSetup(t)
	f.h.ServeHTTP(f.w, f.r)
	gate := testing.AllocsPerRun(1000, func() {
		a, _ := f.gate.Admit(f.r.Context(), clepsydra.PriorityDefault, f.check)
		a.Done(clepsydra.SignalSuccess)
	})
	total := testing.AllocsPerRun(1000, func() {
		clear(f.w.h)
		f.h.ServeHTTP(f.w, f.r)
	})
	if total-gate > 3 {
		t.Fatalf("middleware allocates %v times per request on top of Gate.Admit, want at most 3", total-gate)
	}
}

func BenchmarkHTTPMiddleware(b *testing.B) {
	f := benchSetup(b)
	b.ReportAllocs()
	for b.Loop() {
		clear(f.w.h)
		f.h.ServeHTTP(f.w, f.r)
	}
}

func BenchmarkHTTPBaseline(b *testing.B) {
	f := benchSetup(b)
	h := http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})
	b.ReportAllocs()
	for b.Loop() {
		clear(f.w.h)
		h.ServeHTTP(f.w, f.r)
	}
}
