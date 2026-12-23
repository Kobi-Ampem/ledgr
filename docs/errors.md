# Errors

Every error is an RFC 9457 problem (`Content-Type: application/problem+json`) whose `type`
links to its section here. `detail`, when present, says what to change.

## bad-json
**400.** The body is not one JSON object of the expected shape: malformed JSON, an unknown
field, a wrong type, data after the object, or more than 64 KB.

## idempotency-key-required
**400.** `POST /v1/transfers` needs an `Idempotency-Key` header of 1 to 255 characters. Use a
new key per transfer (a UUID works) and the same key when retrying it.

## idempotency-key-reused
**422.** The key was already used with a different request body. A retry must send the same
body; a new transfer needs a new key.

## unauthorized
**401.** Missing `Authorization: Bearer <key>`, or an unknown key.

## forbidden
**403.** Operators only (approving or rejecting reviews, reconciliation).

## not-found
**404.** No such account, transfer or endpoint for this client. Another client's resources
answer the same way, so ids cannot be probed.

## invalid
**422.** The request is well formed but not allowed: unknown type or kind, amount outside 1 to
10^12 pesewas, payer equal to payee, account kinds that do not match the transfer type, a bad
URL, a bad page limit or cursor.

## insufficient-funds
**422.** The payer's balance would go below its floor (0 for user and merchant accounts). On
approval of a held transfer: the payer spent the money while it waited.

## not-pending
**409.** The transfer has already been approved, rejected or was never held for review.

## rate-limited
**429.** Too many requests from this client. Wait `Retry-After` seconds (always at least 1).

## unavailable
**503.** The database cannot be reached (from `/healthz`).

## internal
**500.** Something failed on ledgr's side; the details are in ledgr's log, not the response.
Safe to retry a transfer with the same Idempotency-Key: nothing was stored for it.
