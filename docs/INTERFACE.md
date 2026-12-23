# Fraud scoring interface

The contract between ledgr and a fraud scorer (built in the momo-fraud-detection project).
ledgr is the client; the scorer is an HTTP service. Implemented on ledgr's side in
`internal/scorer`; tested there against a fake scorer.

## The call

`POST <scorer>/v1/score`, `Content-Type: application/json`, one `transaction.created` event:

```json
{
  "event_id": "4f0c...",
  "txn_id": "9b1e...",
  "created_at": "2026-12-02T10:41:30.335Z",
  "type": "TRANSFER",
  "amount_minor": 125000,
  "currency": "GHS",
  "payer": {"account_id": "...", "balance_before_minor": 300000, "balance_after_minor": 175000},
  "payee": {"account_id": "...", "balance_before_minor": 0, "balance_after_minor": 125000}
}
```

- `type` is one of `TRANSFER`, `CASH_OUT`, `CASH_IN`, `PAYMENT`, `DEBIT`: PaySim's types, so a
  model trained on PaySim needs no mapping.
- Amounts are integers in pesewas (1 GHS = 100). PaySim's amounts are decimals; the scorer
  converts once, in one place.
- Balances mirror PaySim's `oldbalanceOrg`, `newbalanceOrig`, `oldbalanceDest`,
  `newbalanceDest`. They are read just before scoring, without a lock, and describe the
  transfer as if it posted. Known caveat from the scope: in PaySim these fields leak the label;
  the fraud project reports results with and without them.
- `txn_id` is final: if the transfer is created, it has this id.

## The answer

`200 OK` with:

```json
{
  "txn_id": "9b1e...",
  "score": 0.87,
  "decision": "review",
  "threshold": 0.42,
  "model_version": "lgbm-2026-12-10",
  "reasons": ["balance drained to zero", "amount above payer's usual", "new payee"]
}
```

- `txn_id` must echo the request's.
- `score` in [0, 1]; `decision` one of `allow`, `review`, `block`; `reasons` at most 3, short,
  for an analyst.

## Rules ledgr applies

| Situation | ledgr does |
|---|---|
| `allow` | posts the transfer (money moves) |
| `review` | records it as `pending_review`; no money moves until an operator approves |
| `block` | records it as `rejected`; no money moves |
| no answer within **200 ms** | `pending_review`, reason "scorer unavailable: ..." |
| non-200 status, malformed JSON, wrong `txn_id`, unknown decision, score outside [0, 1] | `pending_review`, same |

A failure is never treated as `allow` (decision 0004). Every answer, including failures, is
stored in `transfer_scores` with the model version, for audit.

ledgr scores before taking any lock and rechecks funds under lock when posting, so the scorer
never slows down other transfers. A transfer refused for insufficient funds is not scored.

## Running them together

```
ledgr serve -scorer-url http://127.0.0.1:8000/v1/score
```

or `LEDGR_SCORER_URL`. Without it ledgr allows every transfer and stores no scores.

## Changing the contract

New fields may be added to either side and must be ignored by the other. Anything else
(renaming, changing meaning or units, the timeout) is a new path, `/v2/score`.
