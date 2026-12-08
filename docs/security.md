# Security

Rate limiting is a security control only if the keys it counts cannot be chosen by the attacker. This page covers how to pick keys, how to trust proxies, and what Clepsydra does to keep hostile keys harmless.

## Choose keys the attacker cannot rotate

A key from an unauthenticated header, such as a raw API key or a user ID claimed by the client, can be changed on every request. Each new value gets a fresh bucket, and the limit means nothing.

Use this pattern:

1. **Per-IP rule before authentication**, with `httpgate.ClientIP`. Attackers can rotate addresses too, but addresses cost them money, and IPv6 rotation inside a customer's /64 is grouped into one key.
2. **Per-identity rule after authentication**, with `httpgate.ContextValue` reading the identity your auth middleware verified and stored in the context. An invalid API key fails authentication before it reaches the per-identity rule.

`httpgate.Header` is for trusted headers only, for example an identity header set by your own gateway after it authenticated the request.

## Trusting proxies

`ClientIP` reads the client address from a forwarding header only when the TCP peer is one of `TrustedProxies`. Otherwise the header is ignored, because any client can send `X-Forwarded-For: 1.2.3.4`.

For `X-Forwarded-For`, every proxy appends the address it received the connection from, so the header reads `client, proxy1, proxy2`. `ClientIP` walks it **from the right**, skipping trusted proxies, and returns the first untrusted address. A client that prepends fake addresses only adds entries to the left, which are never reached. If a hop does not parse, the last trusted hop is used.

Configure `TrustedProxies` with exactly your load balancers' and reverse proxies' ranges:

- **Too narrow**: every request appears to come from your proxy, and all clients share one bucket.
- **Too wide**: for example trusting `0.0.0.0/0`. Clients choose their own key.

Other headers:

- `Forwarded` (RFC 7239) is parsed the same way, from the right, reading each element's `for=` parameter. `for=unknown` and obfuscated identifiers (`for=_hidden`) do not parse, so the last trusted hop is used.
- `X-Real-IP` and `CF-Connecting-IP` carry a single value, set by the trusted proxy. They are believed only from a trusted peer, and only when exactly one value is present.

IPv4-mapped IPv6 addresses (`::ffff:1.2.3.4`) are unmapped before matching and masking, so the same client never gets two keys.

## Prefix grouping

By default IPv4 keys are /32 and IPv6 keys are /64. An ISP usually assigns a whole /64 to one customer, who can use any of its 2⁶⁴ addresses; limiting per /128 would be trivially bypassed. Lower `IPv4Prefix` (for example /24) only if you accept that a whole carrier-grade NAT shares one bucket.

## Hostile keys

- **Memory**: memstore caps keys (`WithMaxKeys`, default 2²⁰) and evicts expired keys first, so a flood of unique keys cannot exhaust memory. redisstore keys expire as soon as their bucket is full again.
- **Size and content**: redisstore replaces keys longer than 128 bytes, or containing bytes outside printable ASCII, with a truncated SHA-256 (`HashLong`, the default). `HashAlways` hashes every key, so Redis never holds raw identifiers.
- **Observability**: hooks, metrics and log messages never contain keys. Metric labels are rule, shedder and outcome names only, so cardinality is bounded by your configuration.

## Denial of service against the limiter

- The deny cache (`WithDenyCache`) answers repeated requests for a denied key from memory, so a client hammering a denied key costs no Redis calls.
- The circuit breaker stops calling a failing store, so a Redis outage does not make every request wait for the store timeout.
- The shedder runs before any rule, so an overloaded process rejects work before it reaches Redis.

## Reporting vulnerabilities

See [SECURITY.md](../SECURITY.md).
