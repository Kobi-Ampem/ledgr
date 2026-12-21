# Engineering log

Real bugs (symptom, root cause, fix, lesson) and failed ideas (with numbers), newest last.

## 2 Dec 2026: concurrent migrators crashed on CREATE TABLE IF NOT EXISTS

- **Symptom.** The test that starts 8 migrators at once failed in 7 of the 8 with
  `duplicate key value violates unique constraint "pg_type_typname_nsp_index"`.
- **Root cause.** The first version took the advisory lock inside each migration's
  transaction, but created the `schema_migrations` table before that, unlocked.
  `CREATE TABLE IF NOT EXISTS` checks for the table and then creates it; two sessions can both
  see "no table" and both try to create it, and the loser hits the catalog's unique index.
  The `IF NOT EXISTS` makes the statement idempotent, not safe under concurrency.
- **Fix.** One connection takes a session-level `pg_advisory_lock` before anything else and
  holds it for the whole run; every migration runs on that connection. 5 of 5 runs pass.
- **Lesson.** "Idempotent" and "safe to run twice at the same time" are different properties.
  Several replicas starting together after a deploy is exactly the second case.

## 2 Dec 2026: failed idea, a property test that mostly tested refusals

- **What I tried.** The first property-based test drew a random transfer type and two random
  accounts out of five (one system, three users, one merchant) and an amount from -10 to 50,000.
- **Numbers.** Over 100 runs, 21 of 1,603 steps posted (1.3%). Almost every step was refused
  as invalid, so the invariants were checked against books that barely moved. It still caught a
  planted bug (floor check removed) because one overdraft got through to the database CHECK.
- **Root cause.** Most random type and account pairs are not allowed (a TRANSFER needs two user
  accounts, and so on). On top of that, rapid deliberately favours edge values, so the "rare"
  branch written as `IntRange(0, 9) == 0` was not rare at all.
- **Fix.** Draw accounts of the right kinds for the type 9 times in 10 (the rare branch is a
  middle value, 5), and a non-positive amount 1 time in 20. Three runs: 382 to 540 posted
  (25 to 36%), 632 to 705 refused for insufficient funds, 219 to 262 invalid. The planted bug
  is now caught after 0 or 1 runs.
- **Lesson.** Count what a property test actually exercises before trusting a green result.

## 2 Dec 2026: failed idea, proving the idempotency race with 1,000 concurrent requests

- **What I tried.** 1,000 requests with one Idempotency-Key from 50 goroutines, expecting many
  of them to collide inside the claim (two transactions inserting the same key at once).
- **Numbers.** It passed every time in about 0.1 s, but a temporary counter showed that in 2 of
  3 runs no request lost a claim at all: the first request committed so fast that the other 999
  found the stored response on the fast path and never reached the insert. In the third run 3
  requests raced into the claim. So the test proved "one transfer" but only sometimes exercised
  the code that makes it true under a real race.
- **Fix.** Kept the end-to-end test, and added deterministic tests in `internal/idem`: hold the
  first claim's transaction open, check that a second claim on the same key waits (200 ms), then
  commit (the second claim must lose) or roll back (the second claim must win).
- **Lesson.** A concurrency test that passes quickly may simply not be concurrent. Force the
  interleaving you care about.

## 2 Dec 2026: integer overflow in the backoff ceiling

- **Symptom.** `TestBackoff` failed at attempt 35: `32.785871345s outside [0,
  -351909h41m29.709551616s]`.
- **Root cause.** The ceiling is `base * 2^(attempt-1)`, computed as a shift on a
  `time.Duration` (an int64 of nanoseconds). With a 1 s base, `1s << 34` passes the int64 range
  and wraps to a negative number. This time the overflow was in the test's own expected value;
  the dispatcher guarded with "shift at most 40, keep the result only if it is positive and
  under the cap", which only worked because of which numbers happen to wrap where.
- **Fix.** Shift only when the result cannot pass the cap: `shift < 63 && base <= cap >> shift`.
  No overflow is possible on either side, whatever base and cap are configured. The test now
  checks 200 attempts with a ceiling it computes without shifting past the cap.
- **Lesson.** Retry counts grow without anyone watching; any formula with `2^attempt` needs a
  bound that is checked before the arithmetic, not after.

## 2 Dec 2026: failed idea, 15 retry attempts "with exponential backoff"

- **What I tried.** The first dispatcher used base 2 s, cap 30 min, 15 attempts, picked by feel:
  15 doublings of 2 s is far more than a day.
- **Numbers.** Experiment 3 showed the 15 attempts span about 1 h 17 min (median), because the
  doubling hits the cap after 10 attempts and full jitter halves every gap on average. A
  receiver down for 6 h lost 100% of its events.
- **Fix.** Settings chosen from the sweep: base 2 s, cap 1 h, 80 attempts, about 34 h of
  retries; 0% lost in a simulated 24 h outage.
- **Lesson.** Compute what a retry schedule actually covers; "exponential" stops being
  exponential at the cap, and jitter changes the average.

## 2 Dec 2026: the rate limiter could answer "Retry-After: 0"

- **Symptom.** The rate-limit simulation (experiment 4) never finished. Instrumented, simulated
  time stopped at 2 min 50.476 s while one request was refused and re-queued over a million
  times.
- **Root cause.** Tokens are a float. A refill can land a hair under one token (with 3 per
  second, 333,333,333 ns gives 0.999999999). The request is refused, and the wait
  `(1 - tokens) / rate` is a fraction of a nanosecond, which the conversion to `time.Duration`
  truncated to 0. The API would have sent `Retry-After: 0`, and a client obeying it would
  retry at once and be refused again. The simulated client did exactly that, forever.
- **Fix.** Round the wait up to the next nanosecond, and never send a `Retry-After` below
  1 second. `TestWaitIsNeverZero` reproduces the exact case (it failed with `wait 0s` before the
  fix). The sweep then ran in 1 s.
- **Lesson.** Truncating float-to-integer conversions turn "almost" into "zero". Anything that
  tells a client when to come back must round up.
