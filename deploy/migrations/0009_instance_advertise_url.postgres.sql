-- Additive migration: register each instance's routable base URL.
ALTER TABLE platform_instances ADD COLUMN advertise_url VARCHAR(512) NOT NULL DEFAULT '';
