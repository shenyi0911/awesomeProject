-- Pin stateful sessions to the platform process generation that created them.
ALTER TABLE algorithm_sessions
    ADD COLUMN owner_instance_id VARCHAR(128) NOT NULL DEFAULT '',
    ADD COLUMN owner_generation BIGINT NOT NULL DEFAULT 0;
