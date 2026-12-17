# ledgr

A mobile-money style payments ledger API in Go and Postgres: double-entry bookkeeping,
idempotency keys, signed webhooks with retries, rate limiting and a fraud-scoring hook.

Work in progress.

## Build and test

```
make build
make test
```

The tests start their own throwaway Postgres (needs PostgreSQL 14 or later installed, no root,
no Docker), or use `LEDGR_TEST_DSN` if set.

## Licence

MIT
