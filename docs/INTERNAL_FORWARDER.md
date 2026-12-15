# Internal invocation forwarder

`internal/cluster.Forwarder` sends one bounded, signed HTTP request directly to the exact owner
instance. It uses the fixed `POST /internal/v1/invoke` route, a cryptographically random per-request
nonce, HMAC-SHA256 authentication, a caller context, a bounded client timeout, a pooled direct
transport, a response-size cap, and redirect rejection. Ambient HTTP proxy settings are not used.

The endpoint must be a root absolute `http://` or `https://` URL without userinfo, path prefix,
query, or fragment. The advertised address must identify one platform process, not a load balancer.

The wire payload carries only algorithm code, method, Session ID, and body. It does not carry
trusted owner or generation claims. The receiver reloads Session ownership from shared persistence,
checks its own current lease, and invokes the local-only application method. The public application
routes an existing stateful Session to its exact active owner generation and fails closed if that
owner is unavailable.

## Limits and transport

The request cap is 12 MiB to accommodate base64 encoding of the default 8 MiB public JSON body.
The response cap is 48 MiB to accommodate base64 encoding of the default 32 MiB algorithm response.
The peer transport pools connections, limits active connections per host, bypasses ambient proxies,
and closes idle connections during graceful shutdown.

## Security and delivery semantics

The endpoint requires `cluster.RequireInternal()` followed by `Verifier.Middleware()`. The verifier
uses a bounded process-local replay cache; cache saturation returns HTTP 503. Do not put the
receiver behind a multi-replica load balancer because replay protection is process-local. Use TLS
outside a trusted development network. The secret must be random, shared only among trusted
platform nodes, and at least 32 bytes. Keep clocks synchronized.

The forwarder never retries. A timeout may occur after the owner has started executing, so the
caller may not know whether a non-idempotent operation completed. This is not exactly-once delivery,
and algorithm Session memory is not migrated or recovered after owner loss.

See `SESSION_ROUTING_READINESS.md` and `PRODUCTION_READINESS.md` for deployment requirements and
staging verification.
