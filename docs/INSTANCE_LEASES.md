# Platform instance leases

## Identity and fencing

Every platform process registers an `instance_id` in `platform_instances` and renews a time-bounded
lease. Each process has a random private owner token and a monotonically increasing generation.
Claim, renew, and release operations are conditional on `(instance_id, owner_token, generation)`;
a stale process cannot mutate a lease after a replacement claims a newer generation.

The default lease is 30 seconds and heartbeat interval is 10 seconds. `instance.id` may be
configured for a stable operator-visible identifier; when omitted, a host-prefixed random ID is
generated. Do not run two live processes with the same configured ID.

Lease expiry is evaluated using the database clock, not application-node clocks. Renewal locks
the lease row before reading database time, preventing lock wait time from producing a stale
expiry timestamp. Keep database time synchronized across the database HA topology.

## Failure behavior

A failed heartbeat is terminal for that process lifetime: the manager marks the instance unhealthy
and does not silently reacquire a new generation. Readiness and stateful invocation fail when the
lease is no longer current. A graceful shutdown marks the matching generation stopped; a crash
leaves the lease until expiry.

## Session ownership and routing

New stateful sessions persist `owner_instance_id` and `owner_generation`. Existing-session requests
are routed to that exact live generation using `instance.advertiseURL`; the receiving node reloads
the Session, checks its own lease and generation, and executes through its local Runtime only.
Missing or expired owners fail closed. A restarted process has a newer generation and cannot resume
old in-memory algorithm state. Clients must create a new Session after owner loss or process restart.

When `CLUSTER_HMAC_SECRET` is set, `instance.advertiseURL` is required. It must be a directly
reachable HTTP(S) URL for this process, not `localhost` and not a load balancer that can route to a
different process. All participating nodes must share the same database, use unique instance IDs,
and have the same high-entropy HMAC secret.

## Schema rollout

The `platform_instances` table is included in GORM AutoMigrate. With AutoMigrate disabled, apply
`0007_platform_instances.*.sql`, `0008_session_instance_owner.*.sql`, and
`0009_instance_advertise_url.*.sql` in order before deploying. These changes are additive; legacy
sessions without ownership metadata are rejected rather than opportunistically assigned.
