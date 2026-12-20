// Package ledger holds accounts and moves money between them with double-entry bookkeeping.
package ledger

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Kobi-Ampem/ledgr/internal/outbox"
)

// MaxAmount caps one transfer (10 billion GHS in pesewas), so sums of amounts cannot
// overflow int64. The schema has the same CHECK.
const MaxAmount int64 = 1_000_000_000_000

var (
	ErrNotFound          = errors.New("not found")
	ErrInsufficientFunds = errors.New("insufficient funds")
)

// InvalidError is a request the ledger refuses as malformed or not allowed.
type InvalidError struct{ Reason string }

func (e *InvalidError) Error() string { return e.Reason }

func invalid(format string, a ...any) error { return &InvalidError{fmt.Sprintf(format, a...)} }

type Kind string

const (
	User     Kind = "user"
	Merchant Kind = "merchant"
	System   Kind = "system"
)

type Type string

const (
	Transfer Type = "TRANSFER"
	CashOut  Type = "CASH_OUT"
	CashIn   Type = "CASH_IN"
	Payment  Type = "PAYMENT"
	Debit    Type = "DEBIT"
)

// allowed lists, per transfer type, the payer and payee account kinds (PaySim's types).
var allowed = map[Type][2]Kind{
	Transfer: {User, User},
	CashOut:  {User, System},
	CashIn:   {System, User},
	Payment:  {User, Merchant},
	Debit:    {User, System},
}

type Status string

const (
	Posted        Status = "posted"
	PendingReview Status = "pending_review"
	Rejected      Status = "rejected"
)

type Account struct {
	ID              string    `json:"id"`
	Kind            Kind      `json:"kind"`
	Label           string    `json:"label"`
	Currency        string    `json:"currency"`
	BalanceMinor    int64     `json:"balance_minor"`
	MinBalanceMinor *int64    `json:"min_balance_minor"` // nil: no floor
	CreatedAt       time.Time `json:"created_at"`
}

type Transaction struct {
	ID          string     `json:"id"`
	Type        Type       `json:"type"`
	Status      Status     `json:"status"`
	AmountMinor int64      `json:"amount_minor"`
	Currency    string     `json:"currency"`
	PayerID     string     `json:"payer_id"`
	PayeeID     string     `json:"payee_id"`
	Reference   string     `json:"reference"`
	CreatedAt   time.Time  `json:"created_at"`
	PostedAt    *time.Time `json:"posted_at"`
}

type TransferRequest struct {
	Type        Type   `json:"type"`
	PayerID     string `json:"payer_id"`
	PayeeID     string `json:"payee_id"`
	AmountMinor int64  `json:"amount_minor"`
	Reference   string `json:"reference"`
}

// Validate checks what can be checked without the database.
func (r TransferRequest) Validate() error {
	if _, ok := allowed[r.Type]; !ok {
		return invalid("unknown transfer type %q", r.Type)
	}
	if r.AmountMinor <= 0 || r.AmountMinor > MaxAmount {
		return invalid("amount_minor must be between 1 and %d", MaxAmount)
	}
	if !ValidID(r.PayerID) || !ValidID(r.PayeeID) {
		return invalid("payer_id and payee_id must be UUIDs")
	}
	if r.PayerID == r.PayeeID {
		return invalid("payer and payee must differ")
	}
	if len(r.Reference) > 140 {
		return invalid("reference is longer than 140 bytes")
	}
	return nil
}

// ValidID reports whether s is a UUID in its canonical text form.
func ValidID(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i, c := range s {
		switch {
		case i == 8 || i == 13 || i == 18 || i == 23:
			if c != '-' {
				return false
			}
		case '0' <= c && c <= '9', 'a' <= c && c <= 'f', 'A' <= c && c <= 'F':
		default:
			return false
		}
	}
	return true
}

type Store struct {
	pool *pgxpool.Pool
}

func New(pool *pgxpool.Pool) *Store { return &Store{pool: pool} }

const accountCols = "id, kind, label, currency, balance_minor, min_balance_minor, created_at"

func scanAccount(row pgx.Row) (Account, error) {
	var a Account
	err := row.Scan(&a.ID, &a.Kind, &a.Label, &a.Currency, &a.BalanceMinor, &a.MinBalanceMinor,
		&a.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return a, ErrNotFound
	}
	return a, err
}

// OpenAccount opens an account for a client. User and merchant accounts cannot go below
// zero; system accounts have no floor.
func (s *Store) OpenAccount(ctx context.Context, clientID string, kind Kind, label string) (Account, error) {
	var floor *int64
	switch kind {
	case User, Merchant:
		floor = new(int64(0))
	case System:
	default:
		return Account{}, invalid("unknown account kind %q", kind)
	}
	if len(label) > 140 {
		return Account{}, invalid("label is longer than 140 bytes")
	}
	return scanAccount(s.pool.QueryRow(ctx, `INSERT INTO accounts
		(client_id, kind, label, min_balance_minor) VALUES ($1, $2, $3, $4)
		RETURNING `+accountCols, clientID, kind, label, floor))
}

// Account returns one of the client's accounts.
func (s *Store) Account(ctx context.Context, clientID, id string) (Account, error) {
	if !ValidID(id) {
		return Account{}, ErrNotFound
	}
	return scanAccount(s.pool.QueryRow(ctx, `SELECT `+accountCols+` FROM accounts
		WHERE id = $1 AND client_id = $2`, id, clientID))
}

// Post moves money now: it validates, locks both accounts, writes balanced entries and
// updates both balances in one database transaction.
func (s *Store) Post(ctx context.Context, clientID string, req TransferRequest) (Transaction, error) {
	if err := req.Validate(); err != nil {
		return Transaction{}, err
	}
	var txn Transaction
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var err error
		txn, err = post(ctx, tx, clientID, req)
		return err
	})
	return txn, err
}

// PostTx is Post inside the caller's transaction, for work that must commit with the
// transfer (an idempotency key, an outbox event). It writes nothing when it returns a
// refusal (InvalidError, ErrNotFound or ErrInsufficientFunds), so the caller may still
// commit other work.
func PostTx(ctx context.Context, tx pgx.Tx, clientID string, req TransferRequest) (Transaction, error) {
	if err := req.Validate(); err != nil {
		return Transaction{}, err
	}
	return post(ctx, tx, clientID, req)
}

// IsRefusal reports whether err is a business refusal rather than a failure.
func IsRefusal(err error) bool {
	var inv *InvalidError
	return errors.As(err, &inv) || errors.Is(err, ErrNotFound) || errors.Is(err, ErrInsufficientFunds)
}

// lockPair locks both accounts, in id order whatever the transfer's direction, so that a
// transfer A to B and one B to A cannot each hold one lock and wait for the other.
func lockPair(ctx context.Context, tx pgx.Tx, clientID, payer, payee string) (p, q Account, err error) {
	rows, err := tx.Query(ctx, `SELECT `+accountCols+` FROM accounts
		WHERE id IN ($1, $2) AND client_id = $3 ORDER BY id FOR UPDATE`, payer, payee, clientID)
	if err != nil {
		return p, q, err
	}
	accts, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Account, error) {
		return scanAccount(r)
	})
	if err != nil {
		return p, q, err
	}
	if len(accts) != 2 {
		return p, q, ErrNotFound
	}
	if accts[0].ID == payer {
		return accts[0], accts[1], nil
	}
	return accts[1], accts[0], nil
}

// post does the work of Post inside a caller's transaction.
func post(ctx context.Context, tx pgx.Tx, clientID string, req TransferRequest) (Transaction, error) {
	payer, payee, err := lockPair(ctx, tx, clientID, req.PayerID, req.PayeeID)
	if err != nil {
		return Transaction{}, err
	}
	kinds := allowed[req.Type]
	if payer.Kind != kinds[0] || payee.Kind != kinds[1] {
		return Transaction{}, invalid("%s goes from a %s account to a %s account, not %s to %s",
			req.Type, kinds[0], kinds[1], payer.Kind, payee.Kind)
	}
	if payer.MinBalanceMinor != nil && payer.BalanceMinor-req.AmountMinor < *payer.MinBalanceMinor {
		return Transaction{}, ErrInsufficientFunds
	}
	t, err := scanTxn(tx.QueryRow(ctx, `INSERT INTO transactions
		(client_id, type, status, amount_minor, payer_id, payee_id, reference, posted_at)
		VALUES ($1, $2, 'posted', $3, $4, $5, $6, now())
		RETURNING `+txnCols,
		clientID, req.Type, req.AmountMinor, req.PayerID, req.PayeeID, req.Reference))
	if err != nil {
		return t, err
	}
	if _, err = tx.Exec(ctx, `
		WITH e AS (
			INSERT INTO entries (transaction_id, account_id, amount_minor)
			VALUES ($1, $2, -$4::bigint), ($1, $3, $4::bigint)
			RETURNING account_id, amount_minor)
		UPDATE accounts a SET balance_minor = a.balance_minor + e.amount_minor
		FROM e WHERE a.id = e.account_id`,
		t.ID, req.PayerID, req.PayeeID, req.AmountMinor); err != nil {
		return t, err
	}
	_, err = outbox.Emit(ctx, tx, clientID, "transfer.posted", t)
	return t, err
}

const txnCols = `id, type, status, amount_minor, currency, payer_id, payee_id, reference,
	created_at, posted_at`

func scanTxn(row pgx.Row) (Transaction, error) {
	var t Transaction
	err := row.Scan(&t.ID, &t.Type, &t.Status, &t.AmountMinor, &t.Currency, &t.PayerID,
		&t.PayeeID, &t.Reference, &t.CreatedAt, &t.PostedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return t, ErrNotFound
	}
	return t, err
}

// Transaction returns one of the client's transactions.
func (s *Store) Transaction(ctx context.Context, clientID, id string) (Transaction, error) {
	if !ValidID(id) {
		return Transaction{}, ErrNotFound
	}
	return scanTxn(s.pool.QueryRow(ctx, `SELECT `+txnCols+` FROM transactions
		WHERE id = $1 AND client_id = $2`, id, clientID))
}
