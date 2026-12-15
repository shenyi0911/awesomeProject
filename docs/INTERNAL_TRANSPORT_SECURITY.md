# Internal node transport security

The platform exposes `POST /internal/v1/invoke` only when `CLUSTER_HMAC_SECRET` is configured.
The route is separate from the public API and requires both `X-Platform-Internal: 1` and a
valid HMAC-SHA256 signature. The public Bearer token is not forwarded between nodes.

## Signed request

The signature covers the HTTP method, escaped path, Unix timestamp, nonce, and SHA-256 hash of
the exact request body. Secrets shorter than 32 bytes are rejected. The verifier enforces a
bounded clock-skew window, limits the signed request to 12 MiB, compares signatures in constant
time, restores the verified body, and rejects a nonce reused by that verifier process during the
acceptance window. The replay cache is bounded and pruned periodically; when it reaches capacity,
the verifier fails closed with HTTP 503 rather than allowing unbounded memory growth.

The nonce cache is process-local. Every `instance.advertiseURL` must point directly to one
platform process; do not put a load balancer in front of the internal route. A shared replay store
would be required before changing that topology.

## Response and size limits

The internal protocol transports byte slices as base64 JSON fields. The 12 MiB request cap
accommodates the default 8 MiB public JSON body after base64 expansion. The 48 MiB response cap
accommodates the default 32 MiB algorithm response after base64 expansion and envelope overhead.
If `runtime.maxResponseBytes` is configured above 32 MiB, review and raise the internal response
limit consistently before deployment.

Both ends reject malformed JSON, unknown fields, trailing JSON values, mismatched Session IDs,
invalid status codes, and oversized payloads. Redirects are disabled so internal credentials are
never forwarded to another host.

## Operational requirements

- Set the same high-entropy secret (at least 32 bytes) only on trusted platform nodes.
- When the secret is configured, `instance.advertiseURL` is mandatory and must be a directly
  reachable HTTP(S) base URL for that exact process.
- Use TLS between instances; HMAC authenticates requests but does not encrypt them.
- Keep node clocks synchronized; the default signature acceptance window is 30 seconds.
- Restrict internal network access to peer platform nodes where possible.
- Keep public API authentication enabled independently.

## Delivery semantics

The Forwarder performs one HTTP attempt and never automatically retries. A timeout or connection
loss can occur after the owner starts executing, so the caller may not know whether a non-idempotent
operation completed. This protocol does not provide exactly-once execution or deduplicate a client
replay with a newly signed nonce. Clients must not blindly retry an ambiguous failure.
