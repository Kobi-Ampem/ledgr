# Experiment results

Every run with its settings and results, failures included, newest last. Raw output of each
run is written to `experiments/out/` (not committed).

## 2026-12-02: experiment 1, how to lock accounts during a transfer

- **Command.** `LEDGR_EXPERIMENTS=1 LEDGR_TEST_DSN=<scratch server> go test -v -run
  LockingExperiment ./internal/ledger`
- **Server.** PostgreSQL 17 on this laptop (12 threads, about 2 GB RAM free), Unix socket,
  **fsync on, synchronous_commit on** (durable commits), `deadlock_timeout` 1 s, default
  isolation READ COMMITTED. Pool: pgx default, 12 connections.
- **Workload.** One system float, 8 users funded with 200 GHS each, 2 merchants. 10,000 random
  transfers (half user to user, a quarter payments, a quarter cash-ins) of 0.01 to 30 GHS, fixed
  seed, from 50 goroutines. Few accounts, so contention is high on purpose.
- **Variants.** `rmw`: read balances without locks, write absolute new balances. `relative`: no
  locks, floor checked in Go, `balance = balance + x`. `unordered`: `FOR UPDATE` payer then
  payee. `ordered`: the real code, one `FOR UPDATE` query in id order. `serializable`: no explicit
  locks, SERIALIZABLE, up to 10 immediate retries on serialization failure.

| variant | posted | insufficient | errors | lost updates (accounts) | true balance below floor | retries | transfers/s |
|---|---|---|---|---|---|---|---|
| rmw | 9847 | 70 | 83 deadlock | 11 | 4 | 0 | 120 |
| relative | 9642 | 206 | 63 check, 89 deadlock | 0 | 0 | 0 | 115 |
| unordered | 9631 | 267 | 102 deadlock | 0 | 0 | 0 | 114 |
| **ordered** | **9746** | **254** | **0** | **0** | **0** | **0** | **4598** |
| serializable | 5533 | 1202 | 3213 serialization, 52 deadlock | 0 | 0 | 49777 | 183 |

Whole run: 5 min 16 s.

**Reading.**
- `rmw` is the classic lost update: two transfers read the same balance and the second write
  overwrites the first. 11 of 11 accounts ended with a cached balance different from their
  entries, and 4 user accounts really went below zero (their entries sum is negative) while the
  cached balance said they were fine. The database CHECK could not catch it, because it checks
  the wrong cached number.
- `relative` loses no updates (`balance = balance + x` is atomic in Postgres), but the floor
  check in Go reads a stale balance: 63 overdrafts reached the database, and only the CHECK
  constraint stopped them, as errors (they would be 500s to the client, not a clean 422).
- A surprise: **even the lock-free variants deadlocked** (83 and 89). Their two UPDATEs take row
  locks too, payer first, so A to B and B to A meet in opposite order. Each deadlock costs a
  1 s wait for Postgres to detect it, which is why all three unordered variants run at about
  115 transfers/s against 4,598 for ordered locks: 40 times slower, with 50 workers mostly
  waiting.
- `serializable` is correct but expensive here: 49,777 retries, and 3,213 transfers still failed
  after 10 attempts. With so few hot accounts nearly every pair of transfers conflicts. Retries
  with backoff would fail less, but each conflict is still work thrown away.
- Ordered row locks: no errors, nothing lost, 40 times the throughput. Chosen (decision 0002).

## 2026-12-02: fuzzing the webhook signature parser

- **Command.** `go test -run XXX -fuzz FuzzVerify -fuzztime 30s ./internal/webhook`
- **Property.** No header crashes `Verify`, and none passes without the secret.
- **Result.** 11,492,915 inputs in 30 s, 133 interesting inputs kept by the fuzzer, 0 failures.

## 2026-12-02: experiment 2b, a receiver that fails 30% of requests

- **Command.** `go test -v -run Flaky ./internal/webhook` (part of the normal test suite).
- **Setup.** 1,000 events to one endpoint. The receiver fails 30% of requests (seeded): 15%
  before processing, 15% after processing (the response is lost, so ledgr retries an event the
  receiver already handled). Retry base 1 ms, cap 20 ms, 30 attempts (shrunk so the test runs
  in under a second; the real settings come from experiment 3).

| events | delivered | dead | requests | requests per event | duplicates the receiver absorbed |
|---|---|---|---|---|---|
| 1000 | 1000 | 0 | 1433 | 1.43 | 213 |

**Reading.** 1.43 requests per event is what a 30% failure rate predicts (1 / 0.7 = 1.43). The
213 duplicates (about 15% of requests, as designed) are why receivers must deduplicate by
`Ledgr-Event-Id`: at-least-once delivery means a lost response causes a second delivery.
Every event was processed exactly once by a receiver that deduplicates.
