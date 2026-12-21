-- Per-client rate limit overrides; NULL means the server's default.
ALTER TABLE clients
    ADD COLUMN rate_per_sec double precision CHECK (rate_per_sec > 0),
    ADD COLUMN burst int CHECK (burst >= 1);
