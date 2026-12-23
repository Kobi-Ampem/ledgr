# ledgr

A mobile-money style payments ledger API in Go and Postgres. It moves money between accounts
with double-entry bookkeeping, never charges twice when a phone on a bad network retries,
tells merchants what happened through signed webhooks that survive a day-long outage, limits
runaway clients, and asks a fraud model before any money moves.

Mobile money is how most people in Ghana pay, and it runs over networks that drop. That shapes
everything here: retries are normal, so every transfer is idempotent; merchants' servers go
down, so webhooks retry for 34 hours; and a payment must never be lost or made twice.

## What it guarantees, and how that is checked

| Guarantee | How it is enforced | How it is tested |
|---|---|---|
| Money is never created or lost | each transfer's entries sum to zero, checked by the database at commit (a deferred constraint trigger); entries are append-only | property-based test against a model; `reconcile` |
| No lost updates, no overdraft, no deadlocks | both accounts locked with `SELECT ... FOR UPDATE` in id order (decision 0002) | 10,000 random transfers from 50 workers; experiment 1 compares five strategies |
| A retried request never posts twice | `Idempotency-Key` claimed in the same transaction as the transfer | 1,000 concurrent retries create 1 transfer; the claim race tested deterministically |
| An event is sent if and only if its transfer committed | transactional outbox (decision 0003) | a rolled-back transfer leaves no event |
| Every webhook arrives, signed | retries with backoff and jitter; HMAC-SHA256 with a timestamp | 1,000 events to a receiver failing 30%: all delivered; fuzzed verifier |
| A fraud-check failure never lets money through | scorer timeout or error means "review" (decision 0004) | slow, down, erroring and nonsensical scorers all give review |

67 tests (plus 3 experiments that run on request), all against a real Postgres that the tests
start themselves. CI runs them with Go's race detector.

## Numbers

Measured on a laptop (12 threads, about 2 GB free RAM), Postgres 17 with durable commits
(fsync on), everything on one machine. Details and every run in
[experiments/RESULTS.md](experiments/RESULTS.md).

| Measure | Result |
|---|---|
| Transfers through the full HTTP path, 1,000 accounts | about 5,800/s, p95 10.6 ms |
| Same, 20 hot accounts | about 3,600/s, p95 22.9 ms |
| Ordered row locks against unordered locking | 4,598 against about 115 transfers/s (deadlocks cost 1 s each) |
| SERIALIZABLE with retries, same load | 49,777 retries, 3,213 transfers still failed |
| Read-modify-write without locks | lost updates on 11 of 11 accounts |
| Webhook receiver down for 24 h (simulated) | 0 events lost (base 2 s, cap 1 h, 80 attempts) |
| Honest merchant reconnecting after a 90 s drop | 0.01% of requests rate limited (10/s, burst 200) |

## Run it

Needs Go 1.27 and PostgreSQL 14 or later.

```
make build
export LEDGR_DSN="postgres://user:pass@localhost:5432/ledgr"
bin/ledgr migrate
bin/ledgr create-client -name my-shop          # prints an API key once
bin/ledgr serve                                # 127.0.0.1:8080
```

Or with Docker: `docker compose up --build`, then
`docker compose exec ledgr /ledgr create-client -name me`.

```
K=lk_...   # the key
curl -s -XPOST -H "Authorization: Bearer $K" -d '{"kind":"system"}' localhost:8080/v1/accounts
curl -s -XPOST -H "Authorization: Bearer $K" -d '{"kind":"user","label":"Ama"}' localhost:8080/v1/accounts
curl -s -XPOST -H "Authorization: Bearer $K" -H "Idempotency-Key: $(uuidgen)" \
  -d '{"type":"CASH_IN","payer_id":"<float id>","payee_id":"<Ama id>","amount_minor":5000}' \
  localhost:8080/v1/transfers
```

The full API is in [docs/openapi.yaml](docs/openapi.yaml); errors in
[docs/errors.md](docs/errors.md).

| Command | What |
|---|---|
| `ledgr serve` | API and webhook dispatcher; `-pool`, `-rate`, `-burst`, `-scorer-url` |
| `ledgr migrate` | apply schema migrations (also done by `serve`) |
| `ledgr create-client -name n [-admin]` | an API client; admins approve reviews and reconcile |
| `ledgr reconcile` | check every invariant; exit 1 if any fails |
| `loadgen` | load generator used by experiment 5 |

## How a transfer works

1. **Idempotency.** If the key was used before with the same body, the stored response is
   replayed (`Idempotent-Replayed: true`); with a different body, `422`.
2. **Fraud check.** The transfer gets its id, and the scorer sees it with both balances before
   and after (the interface is in [docs/INTERFACE.md](docs/INTERFACE.md)). No lock is held.
3. **One database transaction:** claim the key; lock both accounts in id order; check the
   account kinds and the payer's floor; insert the transaction (posted, pending review or
   rejected); if posted, write two entries and update both balances; write the outbox event and
   one delivery per webhook endpoint; store the score and the response under the key; commit.
   The zero-sum trigger checks the entries at commit.
4. **Webhooks.** A dispatcher claims due deliveries with `FOR UPDATE SKIP LOCKED`, sends them,
   and retries failures with exponential backoff and full jitter.

Transfer types follow PaySim, the data the fraud model is trained on: `CASH_IN` (system float
to user), `CASH_OUT` and `DEBIT` (user to system), `TRANSFER` (user to user), `PAYMENT` (user
to merchant). User and merchant balances cannot go below zero.

## Receiving webhooks

Each event is a POST with the event as JSON (`id`, `type`, `created_at`, `data`) and two
headers: `Ledgr-Event-Id`, and `Ledgr-Signature: t=<unix>,v1=<hex HMAC-SHA256 of "t.body">`
keyed with the endpoint's secret. Verify the signature, refuse timestamps more than 5 minutes
off, and **deduplicate by event id**: delivery is at least once, and a lost response means the
event comes again. In Go: `webhook.Verify(secret, header, body, time.Now(), webhook.DefaultTolerance)`.
Event types: `transfer.posted`, `transfer.pending_review`, `transfer.rejected`.

The dispatcher refuses to connect to loopback, private and link-local addresses (checked on the
address actually dialled, after DNS), so a registered URL cannot reach internal services.

## Design decisions

- [0001](docs/decisions/0001-double-entry-with-cached-balances.md) double entry with cached
  balances, checked by the database
- [0002](docs/decisions/0002-ordered-row-locks.md) row locks in id order
- [0003](docs/decisions/0003-transactional-outbox-for-webhooks.md) transactional outbox,
  at-least-once delivery
- [0004](docs/decisions/0004-score-outside-the-transaction-and-fail-to-review.md) score
  outside the transaction, fail to review

Bugs found along the way and ideas that failed are in [docs/LOG.md](docs/LOG.md).

## Limits, stated plainly

- One currency (GHS), no fees, no foreign exchange, no real mobile-money network or KYC.
- Rate limits are per process (no Redis): two ledgr processes allow twice the rate.
- The rate-limit and retry settings come from simulations with stated assumptions, not from
  real merchant traffic.
- The throughput numbers are from a laptop running database, server and load generator
  together.
- Idempotency keys and delivered webhook rows are kept forever; production would expire them.
- The Dockerfile and compose file were not run on the development laptop (no Docker there);
  a CI job builds the image. The tests use a local Postgres instead.

## Layout

```
cmd/ledgr        serve, migrate, create-client, reconcile
cmd/loadgen      load generator
internal/ledger  accounts, posting, review queue, entries, reconciliation
internal/api     HTTP handlers, auth, idempotency, rate limiting, errors
internal/idem    idempotency key storage
internal/outbox  events written with the change
internal/webhook signing, endpoints, dispatcher
internal/scorer  fraud scorer client
internal/ratelimit token bucket
internal/db      pool and migrations
internal/pgtest  throwaway Postgres for tests
```

## Licence

MIT
