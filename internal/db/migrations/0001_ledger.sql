-- API clients: each one owns its accounts and transfers.
CREATE TABLE clients (
    id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    name       text NOT NULL,
    key_hash   bytea NOT NULL UNIQUE,          -- SHA-256 of the API key; the key is never stored
    is_admin   boolean NOT NULL DEFAULT false,
    created_at timestamptz NOT NULL DEFAULT now()
);

-- Money is in minor units (pesewas), one currency.
CREATE TABLE accounts (
    id                uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    client_id         uuid NOT NULL REFERENCES clients,
    kind              text NOT NULL CHECK (kind IN ('user', 'merchant', 'system')),
    label             text NOT NULL DEFAULT '',
    currency          text NOT NULL DEFAULT 'GHS' CHECK (currency = 'GHS'),
    -- Cached sum of this account's entries, updated in the same transaction as they are.
    balance_minor     bigint NOT NULL DEFAULT 0,
    -- NULL means no floor (system accounts stand for money outside the ledger).
    min_balance_minor bigint,
    created_at        timestamptz NOT NULL DEFAULT now(),
    CHECK (min_balance_minor IS NULL OR balance_minor >= min_balance_minor)
);

CREATE TABLE transactions (
    id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    client_id    uuid NOT NULL REFERENCES clients,
    type         text NOT NULL CHECK (type IN ('TRANSFER', 'CASH_OUT', 'CASH_IN', 'PAYMENT', 'DEBIT')),
    status       text NOT NULL CHECK (status IN ('posted', 'pending_review', 'rejected')),
    amount_minor bigint NOT NULL CHECK (amount_minor > 0 AND amount_minor <= 1000000000000),
    currency     text NOT NULL DEFAULT 'GHS' CHECK (currency = 'GHS'),
    payer_id     uuid NOT NULL REFERENCES accounts,
    payee_id     uuid NOT NULL REFERENCES accounts,
    reference    text NOT NULL DEFAULT '',
    created_at   timestamptz NOT NULL DEFAULT now(),
    posted_at    timestamptz,
    CHECK (payer_id <> payee_id),
    CHECK ((status = 'posted') = (posted_at IS NOT NULL))
);

-- Append-only. A transaction's entries sum to zero: payer negative, payee positive.
CREATE TABLE entries (
    id             bigserial PRIMARY KEY,
    transaction_id uuid NOT NULL REFERENCES transactions,
    account_id     uuid NOT NULL REFERENCES accounts,
    amount_minor   bigint NOT NULL CHECK (amount_minor <> 0),
    created_at     timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX entries_account_idx ON entries (account_id, id DESC);
CREATE INDEX entries_transaction_idx ON entries (transaction_id);

-- Checked at commit (deferred), after all of a transaction's entries are in, so no code
-- path can commit money that appears or disappears.
CREATE FUNCTION entries_balanced() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    total numeric;
BEGIN
    SELECT sum(amount_minor) INTO total FROM entries WHERE transaction_id = NEW.transaction_id;
    IF total <> 0 THEN
        RAISE EXCEPTION 'transaction % entries sum to %, not 0', NEW.transaction_id, total
            USING ERRCODE = 'check_violation';
    END IF;
    RETURN NULL;
END $$;

CREATE CONSTRAINT TRIGGER entries_balanced
    AFTER INSERT ON entries DEFERRABLE INITIALLY DEFERRED
    FOR EACH ROW EXECUTE FUNCTION entries_balanced();

CREATE FUNCTION entries_append_only() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'entries are append-only' USING ERRCODE = 'insufficient_privilege';
END $$;

CREATE TRIGGER entries_append_only
    BEFORE UPDATE OR DELETE ON entries
    FOR EACH ROW EXECUTE FUNCTION entries_append_only();
