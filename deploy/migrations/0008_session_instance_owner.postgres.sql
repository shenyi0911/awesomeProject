-- Pin stateful sessions to the platform process generation that created them.
ALTER TABLE algorithm_sessions
    ADD COLUMN IF NOT EXISTS owner_instance_id VARCHAR(128) NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS owner_generation BIGINT NOT NULL DEFAULT 0;
