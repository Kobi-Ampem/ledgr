# 0001: double-entry ledger with cached balances, checked by the database

Date: 2 Dec 2026

## Context

A payments ledger must never create or lose money, and reading a balance must stay fast as
history grows. Mobile-money accounts see many small transfers, so an account can have tens of
thousands of entries.

## Options

1. **Single balance column only.** `UPDATE accounts SET balance = balance - x`. Fast, but no
   history: a wrong balance cannot be explained or repaired.
2. **Entries only, balance derived** as `sum(entries)` on every read. Always consistent, but a
   balance check before each transfer gets slower with every entry, and the floor check needs
   that sum under a lock.
3. **Entries plus a cached balance**, both written in the same database transaction, with the
   cache provably equal to the sum of entries.

## Choice

Option 3. Every transfer writes balanced entries (payer negative, payee positive) and updates
both cached balances in one transaction. The database enforces three rules itself:

- a deferred constraint trigger rejects, at commit, any transaction whose entries do not sum
  to zero;
- a CHECK rejects any balance below the account's floor;
- a trigger rejects every UPDATE and DELETE on entries (append-only; mistakes are corrected by
  a new reversing transaction, as in accounting).

`GET /v1/admin/reconcile` recomputes every balance from entries and reports any difference.

## Why

- Constant-time balance reads and floor checks (one locked row).
- The entries are the source of truth; the cache can be checked and, if ever wrong, rebuilt.
- Rules in the database hold even for code paths that are wrong, for manual SQL fixes and for
  future services sharing the database. The application checks them too, to return clear errors.

## Trade-off accepted

Every transfer updates two hot rows, so a single very busy account (a merchant at peak) is a
point of contention; the locking experiment measures it. The deferred trigger adds a `sum` per
entry at commit, cheap with the index on `transaction_id` and two entries per transfer.
