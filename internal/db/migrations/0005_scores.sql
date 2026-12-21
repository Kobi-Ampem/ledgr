-- The fraud scorer's answer for each transfer, kept for analysts and audits.
CREATE TABLE transfer_scores (
    transaction_id uuid PRIMARY KEY REFERENCES transactions,
    score          double precision NOT NULL,
    decision       text NOT NULL CHECK (decision IN ('allow', 'review', 'block')),
    threshold      double precision NOT NULL,
    model_version  text NOT NULL,
    reasons        jsonb NOT NULL DEFAULT '[]',
    created_at     timestamptz NOT NULL DEFAULT now()
);
