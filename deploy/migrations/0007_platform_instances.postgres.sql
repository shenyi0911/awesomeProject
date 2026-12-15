-- Additive migration for process registration and lease fencing.
CREATE TABLE IF NOT EXISTS platform_instances (
    instance_id VARCHAR(128) PRIMARY KEY,
    owner_token VARCHAR(128) NOT NULL,
    generation BIGINT NOT NULL,
    status VARCHAR(16) NOT NULL,
    heartbeat_at TIMESTAMPTZ NOT NULL,
    lease_expires_at TIMESTAMPTZ NOT NULL,
    created_at TIMESTAMPTZ NOT NULL,
    updated_at TIMESTAMPTZ NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_platform_instances_lease
    ON platform_instances (status, lease_expires_at);
