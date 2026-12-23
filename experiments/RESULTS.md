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

## 2026-12-02: experiment 3, webhook retry schedule (base, cap, attempt limit)

- **Command.** `LEDGR_EXPERIMENTS=1 go test -v -run BackoffExperiment ./internal/webhook`
- **Model.** A simulation with the real `Backoff` function (full jitter: each gap is random
  between 0 and min(cap, base x 2^(attempt-1))). 5,000 events per row, seeded. Each event is
  first tried when the receiver's outage starts; every attempt fails during the outage; after
  it, each attempt succeeds with probability 0.7.
- **Goal set before running.** Lose nothing when a merchant's server is down for a whole day
  (24 h); retry a short blip within seconds; do not hammer a server that is down.

**A. Cap** (base 2 s, no attempt limit).

| cap | outage | median delay after recovery | p95 delay after recovery | mean attempts during outage |
|---|---|---|---|---|
| 5m0s | 1h0m0s | 2m7s | 7m36s | 31.0 |
| 5m0s | 12h0m0s | 2m10s | 7m34s | 295.2 |
| 30m0s | 1h0m0s | 12m11s | 46m1s | 13.5 |
| 30m0s | 12h0m0s | 12m52s | 46m20s | 57.6 |
| 1h0m0s | 1h0m0s | 26m34s | 1h32m37s | 12.6 |
| 1h0m0s | 12h0m0s | 25m35s | 1h30m45s | 34.5 |
| 2h0m0s | 1h0m0s | 39m11s | 3h1m7s | 12.4 |
| 2h0m0s | 12h0m0s | 53m6s | 3h10m50s | 23.5 |

**B. Base** (cap 30 min, no attempt limit). Outage 0 s means only the 30% flakiness.

| base | outage | p50 delivered after | p95 delivered after | mean attempts during outage |
|---|---|---|---|---|
| 500ms | 0s | 0s | 900ms | 0.0 |
| 500ms | 1m0s | 41.2s | 6m26s | 8.5 |
| 2s | 0s | 0s | 3.7s | 0.0 |
| 2s | 1m0s | 42s | 6m9.2s | 6.5 |
| 10s | 0s | 0s | 18.3s | 0.0 |
| 10s | 1m0s | 49.8s | 6m59.4s | 4.4 |
| 1m0s | 0s | 0s | 1m49.7s | 0.0 |
| 1m0s | 1m0s | 1m12.5s | 9m33.3s | 2.3 |

**C. Attempt limit** (base 2 s).

| cap | max attempts | outage 6 h | outage 24 h | outage 48 h | median span of all attempts | mean attempts in a 24 h outage |
|---|---|---|---|---|---|---|
| 30m0s | 15 | 100.0% | 100.0% | 100.0% | 1h17m0s | 15.0 |
| 30m0s | 40 | 3.5% | 100.0% | 100.0% | 7h30m0s | 40.0 |
| 30m0s | 60 | 0.0% | 100.0% | 100.0% | 12h31m0s | 60.0 |
| 30m0s | 80 | 0.0% | 100.0% | 100.0% | 17h32m0s | 80.0 |
| 30m0s | 100 | 0.0% | 86.6% | 100.0% | 22h31m0s | 99.5 |
| 30m0s | 120 | 0.0% | 1.2% | 100.0% | 27h32m0s | 105.3 |
| 1h0m0s | 15 | 100.0% | 100.0% | 100.0% | 2h4m0s | 15.0 |
| 1h0m0s | 40 | 0.0% | 100.0% | 100.0% | 14h30m0s | 40.0 |
| 1h0m0s | 60 | 0.0% | 43.2% | 100.0% | 24h32m0s | 57.5 |
| 1h0m0s | 80 | 0.0% | 0.0% | 100.0% | 34h32m0s | 58.5 |
| 1h0m0s | 100 | 0.0% | 0.0% | 90.3% | 44h32m0s | 58.5 |
| 1h0m0s | 120 | 0.0% | 0.0% | 1.7% | 54h35m0s | 58.5 |

**Reading.**
- The provisional setting written into the dispatcher before this sweep (cap 30 min, 15
  attempts) gave up after about 1 h 17 min: any outage longer than that lost every event. With
  full jitter the average gap is half the ceiling, so covering a day takes far more attempts
  than "15 doublings" suggests.
- The cap trades load during an outage against delay after recovery. 5 min: 295 attempts per
  event in a 12 h outage. 2 h: p95 delay after recovery over 3 h. 30 min and 1 h sit between.
- To survive 24 h, cap 30 min needs about 120 attempts (and still lost 1.2%), about 105 of them
  during the outage. Cap 1 h with 80 attempts loses 0% at 24 h with about 58 attempts during it,
  at the price of a p95 delay of about 1.5 h after recovery (46 min with the 30 min cap).
- Base: 2 s retries a blip within 3.7 s at p95 with few extra requests; 0.5 s adds attempts for
  little gain; 60 s makes every blip cost about 2 minutes.
- **Chosen: base 2 s, cap 1 h, 80 attempts** (schedule spans about 34 h). An event still dead
  after that stays in `webhook_deliveries` with its last error, for a manual replay.

## 2026-12-02: experiment 4, default rate limit (rate and burst)

- **Command.** `LEDGR_EXPERIMENTS=1 go test -v -run RateBurst ./internal/ratelimit`
- **Model.** The real `Limiter` with simulated time. The workload is an assumption, not
  measured traffic. **Honest client**: a merchant backend averaging 2 requests/s (Poisson) over
  8 hours; every 5 minutes on average its network drops for 10 to 90 s, and the queued requests
  are all sent the moment it returns. A refused request is retried after `Retry-After` (whole
  seconds, as the API sends it). **Buggy client**: a retry loop sending 200 requests/s for 60 s
  and ignoring `Retry-After`.
- **First attempt hung** (simulated time stopped): it exposed the `Retry-After: 0` bug in
  `docs/LOG.md`. These numbers are from the run after the fix.

| rate/s | burst | honest refused at least once | p99 extra delay | max extra delay | buggy client admitted in 60 s | first second |
|---|---|---|---|---|---|---|
| 5 | 10 | 12.91% | 41s | 1m3s | 309 | 14 |
| 5 | 20 | 11.48% | 38s | 59s | 319 | 24 |
| 5 | 50 | 7.69% | 28s | 51s | 349 | 54 |
| 5 | 100 | 3.34% | 12s | 33s | 399 | 104 |
| 5 | 200 | 0.01% | 0s | 2s | 499 | 200 |
| 10 | 10 | 11.68% | 16s | 24s | 609 | 19 |
| 10 | 20 | 10.36% | 15s | 23s | 619 | 29 |
| 10 | 50 | 6.84% | 11s | 19s | 649 | 59 |
| 10 | 100 | 2.98% | 5s | 13s | 699 | 109 |
| 10 | 200 | 0.01% | 0s | 1s | 799 | 200 |
| 20 | 10 | 11.51% | 13s | 20s | 1209 | 29 |
| 20 | 20 | 10.15% | 7s | 11s | 1219 | 39 |
| 20 | 50 | 6.71% | 5s | 9s | 1249 | 69 |
| 20 | 100 | 2.92% | 2s | 6s | 1299 | 119 |
| 20 | 200 | 0.01% | 0s | 1s | 1399 | 200 |

**Reading.**
- The burst decides whether a reconnect flush gets through. A 90 s drop at 2 requests/s queues
  about 180 requests; with burst 100 or less, 3 to 13% of honest requests are refused at least
  once and wait up to a minute. With burst 200 the flush fits: 0.01% refused, at most 1 to 2 s.
- The rate decides how fast a backlog drains and what a runaway client can do: at 5/s the
  honest client waits up to a minute after a refusal; at 20/s a buggy client gets 1,399
  requests into the database per minute.
- **Chosen: rate 10/s, burst 200.** Honest client: 0.01% refused, max 1 s extra. Buggy client:
  799 of 12,000 requests admitted in 60 s (93% blocked), 200 of them in the first second, which
  is well inside what the ledger handles (experiment 1: 4,598 transfers/s).
- Per-client overrides (`clients.rate_per_sec`, `clients.burst`) exist for merchants whose
  traffic does not fit this model.

## 2026-12-02: experiment 5, connection pool size, throughput and latency

- **Command.** `experiments/pool_sweep.sh "<sizes>" <users> 20000 50`: for each pool size, a
  fresh PostgreSQL 17 (**fsync on**, shared_buffers 128 MB), `ledgr serve` with the rate limit
  lifted, and `loadgen` sending 20,000 TRANSFERs from 50 concurrent clients over HTTP, each with
  its own Idempotency-Key, then `ledgr reconcile`.
- **Machine.** This laptop (12 threads, about 2.5 GB RAM free); Postgres, ledgr and the load
  generator all share it, so absolute numbers are a floor, not a server benchmark. Latency is
  measured by the client and includes HTTP, auth, idempotency, locking and a durable commit.

**1,000 users (little contention).**

| pool | transfers/s | p50 ms | p95 ms | p99 ms | max ms | 201 responses | reconciled |
|---|---|---|---|---|---|---|---|
| 2 | 2133 | 23.0 | 26.8 | 32.4 | 35.0 | 20000 | yes |
| 4 | 3148 | 15.3 | 19.6 | 26.2 | 34.9 | 20000 | yes |
| 8 | 4712 | 10.3 | 12.5 | 20.8 | 24.4 | 20000 | yes |
| 12 | 4906 | 9.6 | 13.1 | 21.8 | 37.5 | 20000 | yes |
| 16 | 5799 | 8.3 | 10.6 | 17.9 | 29.4 | 20000 | yes |
| 32 | 6207 | 7.6 | 11.7 | 17.8 | 50.6 | 20000 | yes |
| 64 | 6403 | 7.2 | 12.5 | 17.1 | 121.0 | 20000 | yes |

**20 users (hot accounts).**

| pool | transfers/s | p50 ms | p95 ms | p99 ms | max ms | 201 responses | reconciled |
|---|---|---|---|---|---|---|---|
| 4 | 3024 | 16.1 | 19.6 | 26.7 | 38.9 | 20000 | yes |
| 8 | 3363 | 14.1 | 19.8 | 31.9 | 54.0 | 20000 | yes |
| 16 | 3614 | 12.5 | 22.9 | 30.7 | 56.1 | 20000 | yes |
| 32 | 3597 | 8.4 | 41.0 | 109.1 | 487.3 | 20000 | yes |
| 64 | 3300 | 3.8 | 62.3 | 258.5 | 1151.4 | 20000 | yes |

**Reading.**
- Little contention: throughput climbs to 16 connections (5,799/s, p95 10.6 ms), then gains
  7 to 10% more at 32 and 64 while the worst request gets slower (max 51 and 121 ms).
- Hot accounts: throughput peaks at 16 (3,614/s); at 32 and 64 it falls, and the tail explodes
  (p99 109 and 259 ms, max 0.5 and 1.2 s). The extra connections do not add work that can run
  in parallel: they queue on the same row locks inside Postgres, where waiting is less fair and
  costs more than waiting for a pool connection.
- Every run reconciled: no money lost under any setting.
- **Chosen: pool of 16** (`ledgr serve -pool`). Headline: about 5,800 durable transfers/s with
  p95 about 11 ms on a laptop, through the full HTTP path.
