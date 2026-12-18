// Package idem stores Idempotency-Key outcomes.
//
// The caller claims a key inside the same database transaction that does the work and saves
// the response there too, so the work and its key commit together or not at all. If two
// requests with one key race, Postgres makes the second Claim wait for the first
// transaction: if it commits, the second Claim returns false and the caller replays the
// stored response; if it rolls back, the second Claim succeeds.
package idem

import (
	"context"
	"crypto/sha256"
	"errors"

	"github.com/jackc/pgx/v5"
)

// Querier is a pool or a transaction.
type Querier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

type Stored struct {
	RequestHash   []byte
	StatusCode    int
	Body          []byte
	TransactionID *string
}

func Hash(canonicalRequest []byte) []byte {
	h := sha256.Sum256(canonicalRequest)
	return h[:]
}

// Get returns the stored outcome for a key, or nil if there is none.
func Get(ctx context.Context, q Querier, clientID, key string) (*Stored, error) {
	var s Stored
	err := q.QueryRow(ctx, `SELECT request_hash, status_code, response_body, transaction_id
		FROM idempotency_keys WHERE client_id = $1 AND key = $2`, clientID, key).Scan(
		&s.RequestHash, &s.StatusCode, &s.Body, &s.TransactionID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &s, nil
}

// Claim inserts a placeholder for the key in tx. It returns false if the key already exists
// (committed by another transaction, possibly after waiting for it).
func Claim(ctx context.Context, tx pgx.Tx, clientID, key string, requestHash []byte) (bool, error) {
	tag, err := tx.Exec(ctx, `INSERT INTO idempotency_keys
		(client_id, key, request_hash, status_code, response_body)
		VALUES ($1, $2, $3, 0, '') ON CONFLICT DO NOTHING`, clientID, key, requestHash)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

// Save records the response for a claimed key, in the same transaction as the work.
func Save(ctx context.Context, tx pgx.Tx, clientID, key string, status int, body []byte, txnID *string) error {
	_, err := tx.Exec(ctx, `UPDATE idempotency_keys
		SET status_code = $3, response_body = $4, transaction_id = $5
		WHERE client_id = $1 AND key = $2`, clientID, key, status, body, txnID)
	return err
}
