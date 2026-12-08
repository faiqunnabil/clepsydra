// SPDX-License-Identifier: Apache-2.0

// Package grpcgate applies a clepsydra.Gate to gRPC servers through unary
// and stream interceptors.
//
// Rate limited calls fail with codes.ResourceExhausted carrying
// QuotaFailure and RetryInfo details. Shed calls fail with
// codes.Unavailable, RetryInfo and the grpc-retry-pushback-ms trailer, so
// clients with a retry policy back off. Admitted calls get the same
// ratelimit-policy and ratelimit headers as httpgate writes for HTTP.
// Health and reflection services are always exempt.
package grpcgate

import (
	"context"
	"errors"
	"math/rand/v2"
	"net/http"
	"strconv"
	"strings"
	"time"

	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/protoadapt"
	"google.golang.org/protobuf/types/known/durationpb"

	"github.com/faiqunnabil/clepsydra"
	"github.com/faiqunnabil/clepsydra/httpgate"
)

// KeyFunc extracts a rate limit key for a call. ok false skips the rule
// for this call.
type KeyFunc func(ctx context.Context, fullMethod string) (key string, ok bool)

// Rule is one rate limit applied by the interceptors.
type Rule struct {
	Limiter *clepsydra.Limiter
	Key     KeyFunc
	// Cost returns the units a call consumes. nil means 1.
	Cost func(ctx context.Context, fullMethod string) int64
}

// Option configures the interceptors.
type Option func(*config)

type config struct {
	rules    []Rule
	priority func(ctx context.Context, fullMethod string) clepsydra.Priority
	exempt   func(ctx context.Context, fullMethod string) bool
	classify func(err error) clepsydra.Signal
}

// WithRules sets the rate limit rules, evaluated in order.
func WithRules(rules ...Rule) Option { return func(c *config) { c.rules = rules } }

// WithPriority sets how a call's shedding priority is chosen. Default
// clepsydra.PriorityDefault.
func WithPriority(f func(ctx context.Context, fullMethod string) clepsydra.Priority) Option {
	return func(c *config) { c.priority = f }
}

// WithExempt skips admission control for calls f accepts. The health and
// reflection services are exempt regardless.
func WithExempt(f func(ctx context.Context, fullMethod string) bool) Option {
	return func(c *config) { c.exempt = f }
}

// WithClassifier sets how a finished call is reported to the shedder.
// The default is DefaultClassifier. Streams report clepsydra.SignalIgnored
// unless the classifier returns clepsydra.SignalDropped, because a
// stream's lifetime says nothing about server capacity.
func WithClassifier(f func(err error) clepsydra.Signal) Option {
	return func(c *config) { c.classify = f }
}

// DefaultClassifier reports DeadlineExceeded, Unavailable and
// ResourceExhausted as clepsydra.SignalDropped, Canceled as
// clepsydra.SignalIgnored, and anything else as clepsydra.SignalSuccess.
// Context errors returned by a handler count as their gRPC codes.
func DefaultClassifier(err error) clepsydra.Signal {
	switch {
	case errors.Is(err, context.Canceled):
		return clepsydra.SignalIgnored
	case errors.Is(err, context.DeadlineExceeded):
		return clepsydra.SignalDropped
	}
	switch status.Code(err) {
	case codes.DeadlineExceeded, codes.Unavailable, codes.ResourceExhausted:
		return clepsydra.SignalDropped
	case codes.Canceled:
		return clepsydra.SignalIgnored
	default:
		return clepsydra.SignalSuccess
	}
}

func newConfig(opts []Option) *config {
	c := &config{classify: DefaultClassifier}
	for _, opt := range opts {
		opt(c)
	}
	return c
}

func alwaysExempt(fullMethod string) bool {
	return strings.HasPrefix(fullMethod, "/grpc.health.v1.Health/") || strings.HasPrefix(fullMethod, "/grpc.reflection.")
}

func (c *config) isExempt(ctx context.Context, fullMethod string) bool {
	return alwaysExempt(fullMethod) || c.exempt != nil && c.exempt(ctx, fullMethod)
}

// UnaryServerInterceptor returns an interceptor admitting unary calls
// through g.
func UnaryServerInterceptor(g *clepsydra.Gate, opts ...Option) grpc.UnaryServerInterceptor {
	c := newConfig(opts)
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (resp any, err error) {
		if c.isExempt(ctx, info.FullMethod) {
			return handler(ctx, req)
		}
		adm, md, err := c.admit(ctx, g, info.FullMethod, func(md metadata.MD) error { return grpc.SetTrailer(ctx, md) })
		if err != nil {
			return nil, err
		}
		if md != nil {
			_ = grpc.SetHeader(ctx, md)
		}
		completed := false
		defer func() {
			sig := clepsydra.SignalDropped
			if completed {
				sig = c.classify(err)
			}
			adm.Done(sig)
		}()
		resp, err = handler(ctx, req)
		completed = true
		return resp, err
	}
}

// StreamServerInterceptor returns an interceptor admitting streams through
// g when they open. A stream holds its shedder slot until the handler
// returns; use a separate Gate with a Fixed limit for long-lived streams.
func StreamServerInterceptor(g *clepsydra.Gate, opts ...Option) grpc.StreamServerInterceptor {
	c := newConfig(opts)
	return func(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) (err error) {
		ctx := ss.Context()
		if c.isExempt(ctx, info.FullMethod) {
			return handler(srv, ss)
		}
		adm, md, err := c.admit(ctx, g, info.FullMethod, func(md metadata.MD) error { ss.SetTrailer(md); return nil })
		if err != nil {
			return err
		}
		if md != nil {
			_ = ss.SetHeader(md)
		}
		completed := false
		defer func() {
			sig := clepsydra.SignalDropped
			if completed && c.classify(err) != clepsydra.SignalDropped {
				sig = clepsydra.SignalIgnored
			}
			adm.Done(sig)
		}()
		err = handler(srv, ss)
		completed = true
		return err
	}
}

// admit runs the gate and returns the rate limit headers for an admitted
// call, or the status error for a rejected one.
func (c *config) admit(ctx context.Context, g *clepsydra.Gate, method string, setTrailer func(metadata.MD) error) (clepsydra.Admission, metadata.MD, error) {
	p := clepsydra.PriorityDefault
	if c.priority != nil {
		p = c.priority(ctx, method)
	}
	checks := make([]clepsydra.Check, 0, len(c.rules))
	for _, rule := range c.rules {
		key, ok := rule.Key(ctx, method)
		if !ok {
			continue
		}
		check := clepsydra.Check{Limiter: rule.Limiter, Key: key}
		if rule.Cost != nil {
			check.Cost = rule.Cost(ctx, method)
		}
		checks = append(checks, check)
	}
	adm, d := g.Admit(ctx, p, checks...)
	if !d.OK() {
		return adm, nil, reject(d, setTrailer)
	}
	if len(checks) == 0 {
		return adm, nil, nil
	}
	return adm, rateLimitMetadata(d, checks), nil
}

// rateLimitMetadata formats the headers with httpgate, so HTTP and gRPC
// clients see identical values.
func rateLimitMetadata(d clepsydra.Decision, checks []clepsydra.Check) metadata.MD {
	h := http.Header{}
	policies := make([]string, 0, len(checks))
	for _, check := range checks {
		q := check.Limiter.Quota()
		httpgate.WriteRateLimitHeaders(h, "", clepsydra.Decision{
			Outcome: clepsydra.OutcomeAllowed,
			Rule:    check.Limiter.Name(),
			Limit:   q.Burst,
			Window:  time.Duration(q.Burst) * q.EmissionInterval(),
		}, httpgate.HeaderIETF)
		policies = append(policies, h.Get("Ratelimit-Policy"))
	}
	httpgate.WriteRateLimitHeaders(h, "", d, httpgate.HeaderIETF)
	return metadata.Pairs("ratelimit-policy", strings.Join(policies, ", "), "ratelimit", h.Get("Ratelimit"))
}

const (
	overloadRetryBase   = time.Second
	overloadRetryJitter = time.Second
)

func reject(d clepsydra.Decision, setTrailer func(metadata.MD) error) error {
	var st *status.Status
	retry := d.RetryAfter
	switch d.Outcome {
	case clepsydra.OutcomeRateLimited:
		st = status.New(codes.ResourceExhausted, "clepsydra: rate limit exceeded")
		st = withDetails(st,
			&errdetails.QuotaFailure{Violations: []*errdetails.QuotaFailure_Violation{{
				Subject:     d.Rule,
				Description: "rate limit exceeded",
			}}},
			&errdetails.RetryInfo{RetryDelay: durationpb.New(retry)})
	case clepsydra.OutcomeOverloaded:
		retry = overloadRetryBase + rand.N(overloadRetryJitter) //nolint:gosec // jitter only spreads retries, it needs no unpredictability
		_ = setTrailer(metadata.Pairs("grpc-retry-pushback-ms", strconv.FormatInt(retry.Milliseconds(), 10)))
		st = withDetails(status.New(codes.Unavailable, "clepsydra: server overloaded"),
			&errdetails.RetryInfo{RetryDelay: durationpb.New(retry)})
	default:
		st = withDetails(status.New(codes.Unavailable, "clepsydra: rate limit store unavailable"),
			&errdetails.RetryInfo{RetryDelay: durationpb.New(retry)})
	}
	return st.Err()
}

func withDetails(st *status.Status, details ...protoadapt.MessageV1) *status.Status {
	if withD, err := st.WithDetails(details...); err == nil {
		return withD
	}
	return st
}
