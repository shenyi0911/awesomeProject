-- Additive migration for process registration and lease fencing.
CREATE TABLE IF NOT EXISTS platform_instances (
    instance_id VARCHAR(128) NOT NULL PRIMARY KEY,
    owner_token VARCHAR(128) NOT NULL,
    generation BIGINT NOT NULL,
    status VARCHAR(16) NOT NULL,
    heartbeat_at DATETIME(3) NOT NULL,
    lease_expires_at DATETIME(3) NOT NULL,
    created_at DATETIME(3) NOT NULL,
    updated_at DATETIME(3) NOT NULL,
    INDEX idx_platform_instances_lease (status, lease_expires_at)
) ENGINE=InnoDB;
