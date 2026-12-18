-- One row per (client, Idempotency-Key): the request's hash and the response sent, so a
-- retry gets the same answer and never a second transfer.
CREATE TABLE idempotency_keys (
    client_id      uuid NOT NULL REFERENCES clients,
    key            text NOT NULL CHECK (length(key) BETWEEN 1 AND 255),
    request_hash   bytea NOT NULL,
    status_code    int NOT NULL,
    response_body  bytea NOT NULL,
    transaction_id uuid REFERENCES transactions,
    created_at     timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (client_id, key)
);
