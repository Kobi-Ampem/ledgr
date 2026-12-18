# 0002: lock both accounts with SELECT ... FOR UPDATE, in id order

Date: 2 Dec 2026

## Context

Two transfers touching the same account at the same moment must not lose an update or let a
balance cross its floor. Mobile money has hot accounts (a busy merchant, an agent's float), so
contention is normal, not rare.

## Options

1. No locks; read, check, write the new balance (read-modify-write).
2. No locks; check in the application, `balance = balance + x`, rely on the CHECK constraint.
3. `SELECT ... FOR UPDATE` on the payer, then the payee.
4. `SELECT ... FOR UPDATE` on both in one query, ordered by account id.
5. SERIALIZABLE isolation with retries, no explicit locks.

## Choice

Option 4. Experiment 1 in `experiments/RESULTS.md` ran all five under 50 workers with durable
commits.

## Why

- Options 1 and 2 are wrong: option 1 lost updates on 11 of 11 accounts and let 4 accounts go
  truly negative; option 2 let 63 overdrafts reach the database, stopped only by the CHECK as
  errors.
- Options 1, 2 and 3 all deadlock (83 to 102 times in 10,000 transfers), because they lock the
  two rows in transfer direction. Each deadlock waits 1 s before Postgres breaks it; throughput
  fell to about 115 transfers/s.
- Option 5 is correct but threw away work on 49,777 retries and still failed 3,213 transfers.
- Option 4: 0 errors, 0 lost updates, 4,598 transfers/s. One query takes both locks; `ORDER BY
  id` makes every transfer lock in the same global order, so a cycle of waits cannot form.

## Trade-off accepted

Transfers on the same account run one at a time (that is the point of the lock). A single very
hot account caps at roughly one transfer per lock-hold time; spreading a merchant over several
sub-accounts is the known fix and is out of scope. Every code path that touches balances must
use `lockPair`; a second path that locks in another order would bring deadlocks back.
