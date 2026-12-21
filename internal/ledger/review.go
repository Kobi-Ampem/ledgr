package ledger

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/Kobi-Ampem/ledgr/internal/outbox"
)

// ErrNotPending means the transfer has already been decided.
var ErrNotPending = errors.New("transfer is not pending review")

// Approve posts a transfer held for review. Funds are checked again now: the payer may have
// spent the money while the transfer waited. Approve and Reject act for an operator, across
// clients.
func (s *Store) Approve(ctx context.Context, id string) (Transaction, error) {
	return s.decide(ctx, id, func(tx pgx.Tx, t Transaction, clientID string) (Transaction, error) {
		payer, _, err := lockPair(ctx, tx, clientID, t.PayerID, t.PayeeID)
		if err != nil {
			return t, err
		}
		if !covers(payer, t.AmountMinor) {
			return t, ErrInsufficientFunds // stays pending; the operator may reject it
		}
		t, err = scanTxn(tx.QueryRow(ctx, `UPDATE transactions
			SET status = 'posted', posted_at = now() WHERE id = $1 RETURNING `+txnCols, t.ID))
		if err != nil {
			return t, err
		}
		if err := writeEntries(ctx, tx, t); err != nil {
			return t, err
		}
		_, err = outbox.Emit(ctx, tx, clientID, "transfer.posted", t)
		return t, err
	})
}

// Reject closes a transfer held for review without moving money.
func (s *Store) Reject(ctx context.Context, id string) (Transaction, error) {
	return s.decide(ctx, id, func(tx pgx.Tx, t Transaction, clientID string) (Transaction, error) {
		t, err := scanTxn(tx.QueryRow(ctx, `UPDATE transactions SET status = 'rejected'
			WHERE id = $1 RETURNING `+txnCols, t.ID))
		if err != nil {
			return t, err
		}
		_, err = outbox.Emit(ctx, tx, clientID, "transfer.rejected", t)
		return t, err
	})
}

// decide locks a pending transfer and applies f in one transaction. Locking the transfer
// row first means two operators deciding at once are served one after the other, and the
// second sees it is no longer pending.
func (s *Store) decide(ctx context.Context, id string,
	f func(tx pgx.Tx, t Transaction, clientID string) (Transaction, error)) (Transaction, error) {
	if !ValidID(id) {
		return Transaction{}, ErrNotFound
	}
	var out Transaction
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var clientID string
		var t Transaction
		err := tx.QueryRow(ctx, `SELECT client_id, `+txnCols+` FROM transactions
			WHERE id = $1 FOR UPDATE`, id).Scan(&clientID, &t.ID, &t.Type, &t.Status,
			&t.AmountMinor, &t.Currency, &t.PayerID, &t.PayeeID, &t.Reference, &t.CreatedAt,
			&t.PostedAt)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if t.Status != PendingReview {
			return ErrNotPending
		}
		out, err = f(tx, t, clientID)
		return err
	})
	return out, err
}

// Snapshot reads both accounts of a transfer without locking, to describe it to the fraud
// scorer before posting. The balances may move before the transfer posts; the posting
// itself rechecks funds under lock.
func (s *Store) Snapshot(ctx context.Context, clientID string, req TransferRequest) (payer, payee Account, err error) {
	if payer, err = s.Account(ctx, clientID, req.PayerID); err != nil {
		return
	}
	payee, err = s.Account(ctx, clientID, req.PayeeID)
	return
}

// NewID returns a random (version 4) UUID.
func NewID() string {
	var b [16]byte
	rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40 // version 4
	b[8] = b[8]&0x3f | 0x80 // RFC 4122 variant
	h := hex.EncodeToString(b[:])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}

// SaveScoreTx records the fraud scorer's answer for a transfer, in the transfer's transaction.
func SaveScoreTx(ctx context.Context, tx pgx.Tx, txnID string, score float64, decision string,
	threshold float64, modelVersion string, reasons []string) error {
	if reasons == nil {
		reasons = []string{}
	}
	_, err := tx.Exec(ctx, `INSERT INTO transfer_scores
		(transaction_id, score, decision, threshold, model_version, reasons)
		VALUES ($1, $2, $3, $4, $5, $6)`, txnID, score, decision, threshold, modelVersion, reasons)
	return err
}
