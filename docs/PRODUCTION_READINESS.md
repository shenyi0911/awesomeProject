# Production readiness gate

This checklist is intentionally stricter than a successful unit-test run. Stateful multi-instance
routing depends on the database lease, the owner process, its in-memory algorithm Runtime, and the
network path all remaining consistent.

## Required before enabling multi-instance routing

1. Run all schema migrations through `0009_instance_advertise_url` on the shared production DB.
2. Configure a unique `instance.id` on every process.
3. Configure a root HTTP(S) `instance.advertiseURL` that resolves directly to that process.
4. Set the same high-entropy `CLUSTER_HMAC_SECRET` (at least 32 bytes) on all peers.
5. Use TLS or an isolated trusted network and restrict `/internal/v1/invoke` to peer nodes.
6. Ensure the same algorithm release artifacts and Runtime dependencies are available on every node.
7. Keep `runtime.maxResponseBytes` at or below 32 MiB unless the internal response limit is raised too.
8. Keep the default public JSON body limit at or below the internal request cap's supported base64 size.
9. Verify `/ready` is monitored and that a lease-renewal failure removes the process from service.

## Required staging exercises

- Start two independent platform processes with distinct IDs, direct advertise URLs, the same DB,
  and the same HMAC secret.
- Create a stateful Session on node A; send its next invocation to node B and verify it executes
  on A, returns the same Session ID, and is never executed on B.
- Send concurrent requests for the same Session through both nodes; verify the owner Runtime
  serializes them.
- Stop node A gracefully and verify its lease is released and its old Session is rejected.
- Kill node A without graceful shutdown; verify peers stop routing after its lease expires.
- Restart node A with the same instance ID; verify the generation increments and old Sessions are
  rejected rather than attached to the new Runtime process.
- Interrupt the network after the owner receives a request; verify no automatic retry occurs and
  clients treat the result as ambiguous.
- Exercise invalid HMAC, stale timestamp, replay, oversized body, redirect, wrong response
  Session ID, and owner-generation mismatch cases.

## Delivery guarantee

The platform currently provides owner routing, lease fencing, local per-Session serialization,
strict internal transport validation, and one-shot forwarding. It does not provide durable
idempotency, exactly-once execution, algorithm-memory migration, or automatic Session recovery.
Non-idempotent operations must not be blindly replayed after an ambiguous timeout.
