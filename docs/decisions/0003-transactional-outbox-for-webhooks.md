# 0003: webhooks through a transactional outbox, delivered at least once

Date: 2 Dec 2026

## Context

When a transfer posts, the merchant's server must be told. The transfer lives in Postgres; the
notification is an HTTP call to a server ledgr does not control, which can be slow, down for
hours, or answer and then lose the answer.

## Options

1. **Call the webhook inside the request**, after committing. If the process dies between the
   commit and the call, the event is lost; if the merchant is down, the client waits or the
   event is lost.
2. **Call it before committing.** A merchant could be told about a transfer that then rolls
   back: money that never moved.
3. **A message broker** (Kafka, RabbitMQ). Publishing is a second system: commit then publish
   has the gap of option 1, and publish then commit has the gap of option 2, unless the broker
   joins a distributed transaction.
4. **Transactional outbox.** Write the event to an `outbox` table in the same database
   transaction as the transfer; a dispatcher reads the table and sends.

## Choice

Option 4, with one `webhook_deliveries` row per event and endpoint holding its state, attempts
and next retry time. Dispatchers claim due rows with `FOR UPDATE SKIP LOCKED` and lease them by
moving `next_attempt_at` forward, then send outside any transaction.

## Why

- An event exists if and only if its transfer committed: one transaction, no gap. The test
  `TestNoEventWithoutTheChange` rolls back a posted transfer and finds no event.
- No new infrastructure: the same Postgres, backed up with the ledger.
- `SKIP LOCKED` lets several dispatchers share the table without sending the same row twice in
  one round (`TestDispatchersDoNotShareRows`, 200 events, 4 dispatchers).
- Leasing instead of holding a transaction during the HTTP call means a slow merchant never
  holds a database connection or row lock.

## Trade-off accepted

- **At least once, not exactly once.** If a dispatcher sends, the merchant processes, and the
  answer is lost (or the dispatcher dies before recording it), the event is sent again. Exactly
  once across a network to a system ledgr does not control is not achievable; instead every
  request carries `Ledgr-Event-Id` and receivers deduplicate (experiment 2b: 213 duplicates in
  1,433 requests at 30% failure, all absorbed).
- **Latency.** Events wait for the dispatcher's next poll (1 s when idle). Postgres
  `LISTEN/NOTIFY` could wake it sooner; not needed at this scale.
- **Table growth.** Delivered rows stay for audit; a retention job would trim them in production.
- **Order.** Events for one endpoint can arrive out of order when one is retried; each event
  carries the full transfer and its status, so receivers do not need order.
