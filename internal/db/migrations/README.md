# Migrations

`NNNN_name.sql`, applied in order by `ledgr migrate` (and by `ledgr serve` at start-up). Each
file runs in its own transaction and is recorded in `schema_migrations`. Never edit a file that
has been applied anywhere; add a new one.
