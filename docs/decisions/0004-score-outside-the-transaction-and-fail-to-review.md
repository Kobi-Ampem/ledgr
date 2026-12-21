# 0004: score before locking, and treat any scorer failure as "review"

Date: 2 Dec 2026

## Context

Every transfer is checked by a fraud model (the momo-fraud-detection service) through
`POST /v1/score`, which may take up to 200 ms (the agreed timeout). The model needs the
balances before and after, as in PaySim. Posting holds row locks on both accounts
(decision 0002).

## Options

1. **Score inside the posting transaction**, after locking: exact balances, but both accounts
   stay locked for up to 200 ms per transfer. Experiment 1 posted 4,598 transfers/s with locks
   held for well under a millisecond; holding them for a network call would cap a hot account
   near 5 transfers/s, and a slow scorer would stall every transfer touching it.
2. **Score before the transaction**, from an unlocked snapshot of the balances; then lock,
   recheck funds and post.
3. **Post first, score afterwards** and reverse fraud later: fastest, but money moves before
   anyone looks, which is what fraud checks are for.

On failure (timeout, error, nonsense answer):
- **fail open**: allow, so an outage of the fraud service does not stop payments;
- **fail closed**: block;
- **fail to review**: hold the transfer, no money moved, for an operator.

## Choice

Option 2, failing to review. The transfer's id is chosen before scoring so the score and the
transfer share it; the score, the transfer (posted, pending review or rejected) and the
idempotency key commit together, and the score is kept in `transfer_scores` for audit.
Operators approve (funds rechecked under lock) or reject.

## Why

- No lock is held during a network call; posting stays as fast as experiment 1 measured.
- The snapshot can be stale by the time of posting, but it only feeds the model: the funds
  check that matters runs again under lock, and a transfer that no longer fits is refused.
- Failing open would make the fraud check something an attacker can switch off by overloading
  the scorer. Failing closed would refuse honest payments during an outage with no way back.
  Review keeps the money where it is and lets a person decide; tests cover a slow, down,
  erroring and nonsensical scorer, and every case becomes review.

## Trade-off accepted

- If the scorer is down, every transfer waits for an operator: the review queue grows, and
  payments slow down instead of stopping or flowing unchecked. A production system would add
  alerting on the share of "unavailable" decisions.
- A transfer refused for insufficient funds is not scored, and a concurrent retry with the same
  idempotency key may be scored twice before one of them claims the key; the second score is
  discarded.
- The model sees balances that may be a few milliseconds old.
