# Internal invocation endpoint (v17)

The platform exposes `POST /internal/v1/invoke` only when `CLUSTER_HMAC_SECRET` is configured.
The secret must contain at least 32 bytes and be identical on every participating node. When the
secret is set, `instance.advertiseURL` is mandatory. Advertised URLs must be root HTTP(S) URLs for
the exact process; URL path prefixes, credentials, query strings, fragments, and load balancers are
not supported.

Requests carry `X-Platform-Internal: 1` and HMAC timestamp, nonce, and signature headers. The
endpoint is exempt from public bearer-token middleware only because it has its own mandatory HMAC
verifier. Do not expose it to untrusted networks. Use TLS and network policy.

The narrow request schema contains `code`, `method`, `sessionId`, and base64-encoded `body` (the
JSON representation of `[]byte`). A non-empty Session ID is mandatory, preventing this internal
endpoint from creating a new Session. The receiver delegates to `InvokeLocal`, which re-resolves
the Session and checks local lease ownership before Runtime execution. It never enters owner
discovery or outbound forwarding.

## Limits and validation

The internal request limit is 12 MiB to accommodate the default 8 MiB public JSON request after
base64 expansion. The internal response limit is 48 MiB to accommodate the default 32 MiB algorithm
response after base64 expansion. If `runtime.maxResponseBytes` is configured above 32 MiB, review
the internal response cap before deployment. The global body-limit middleware applies the larger
limit only to this exact internal route; public JSON limits remain unchanged.

The receiver rejects non-JSON content types, malformed or oversized payloads, unknown fields,
trailing JSON values, empty Session IDs, and invalid code/method names. The forwarder rejects
redirects, non-JSON responses, unknown response fields, trailing response data, invalid status
codes, non-empty error envelopes, and mismatched Session IDs. The verifier's process-local replay
cache is bounded; saturation fails closed with HTTP 503.

## Routing and delivery semantics

Public InvokeApp performs owner discovery and one-shot outbound forwarding for existing stateful
Sessions. The receiver revalidates Session ownership and generation, then executes locally exactly
once per received HTTP request. The protocol does not deduplicate client retries with new nonces
and does not provide exactly-once execution across ambiguous network failures. The forwarder never
automatically retries. See `SESSION_ROUTING_READINESS.md` for deployment and failure boundaries.
