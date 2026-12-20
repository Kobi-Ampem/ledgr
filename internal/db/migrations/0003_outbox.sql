-- Endpoints a client registers to receive events.
CREATE TABLE webhook_endpoints (
    id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    client_id  uuid NOT NULL REFERENCES clients,
    url        text NOT NULL,
    secret     text NOT NULL,                   -- HMAC key, shown to the client once
    active     boolean NOT NULL DEFAULT true,
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX webhook_endpoints_client_idx ON webhook_endpoints (client_id) WHERE active;

-- Events, written in the same transaction as the change they describe.
CREATE TABLE outbox (
    id         bigserial PRIMARY KEY,
    event_id   uuid NOT NULL UNIQUE DEFAULT gen_random_uuid(),
    client_id  uuid NOT NULL REFERENCES clients,
    type       text NOT NULL,
    payload    jsonb NOT NULL,                  -- the full event body as sent
    created_at timestamptz NOT NULL DEFAULT now()
);

-- One row per event and endpoint: the delivery's state and retry schedule.
CREATE TABLE webhook_deliveries (
    id              bigserial PRIMARY KEY,
    outbox_id       bigint NOT NULL REFERENCES outbox,
    endpoint_id     uuid NOT NULL REFERENCES webhook_endpoints,
    status          text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'delivered', 'dead')),
    attempts        int NOT NULL DEFAULT 0,
    next_attempt_at timestamptz NOT NULL DEFAULT now(),
    last_error      text NOT NULL DEFAULT '',
    delivered_at    timestamptz,
    UNIQUE (outbox_id, endpoint_id)
);
CREATE INDEX webhook_deliveries_due_idx ON webhook_deliveries (next_attempt_at) WHERE status = 'pending';
