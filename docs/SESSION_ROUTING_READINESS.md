# Stateful session routing readiness

## Request flow

For a stateful algorithm invocation carrying an existing `X-Session-Id`, the public application
performs a read-only owner lookup. If the owner is this exact process generation, execution
continues locally. Otherwise it resolves the active lease by `(instance_id, generation)` and sends
one signed request to that instance's `advertiseURL`.

The receiver accepts requests only on `/internal/v1/invoke`, behind both the internal marker and
HMAC verifier. It invokes `InvokeLocal`, which cannot forward again. The receiver re-loads and
validates the Session, checks local lease ownership, acquires the local session execution guard,
and invokes its own Runtime.

## Deployment checklist

- [ ] All nodes use the same PostgreSQL or MySQL database and have applied migrations 0007-0009.
- [ ] Every node has a unique `instance.id` and directly reachable `instance.advertiseURL`.
- [ ] Every node has the same high-entropy `CLUSTER_HMAC_SECRET` (at least 32 bytes).
- [ ] Internal node traffic is protected by TLS or an isolated trusted network.
- [ ] Internal URLs point to individual nodes, not a load balancer.
- [ ] Node clocks and database clocks are synchronized.
- [ ] Algorithm runtime artifacts and dependencies are available on every node.
- [ ] Readiness, lease loss, owner restart, and network partition behavior have been exercised in staging.

## Delivery semantics and limitations

The Forwarder makes one HTTP attempt and does not retry. A timeout or connection loss can occur
after the owner starts executing; therefore the caller may not know whether a non-idempotent call
completed. There is no durable idempotency ledger and no exactly-once guarantee. A new client retry
uses a new nonce and may execute the operation again.

Session execution is serialized by a process-local guard on the owner node. This does not migrate
algorithm memory, recover sessions after owner loss, or provide distributed execution locking if
two processes somehow share the same generation. Lease fencing and owner-generation checks reject
stale processes, but operators must still prevent split-brain database configurations.

## Verification scope

Unit tests cover owner routing decisions, fail-closed stale owner behavior, local owner execution,
HMAC forwarding, internal receiver validation, and single local execution in an in-process HTTP
test. They are not a substitute for a staging test with two independent Go processes, a shared
real database, actual algorithm runtimes, and forced network/lease failures.
