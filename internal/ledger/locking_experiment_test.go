package ledger

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// TestLockingExperiment compares ways of posting a transfer under 50 concurrent workers
// (experiment 1 in experiments/RESULTS.md). It runs only with LEDGR_EXPERIMENTS=1. The
// variants below are deliberately wrong or slower versions kept here, not in the ledger:
//
//	rmw        read balances without locks, write absolute new balances (read-modify-write)
//	relative   read without locks, check the floor in Go, update balance = balance + x
//	unordered  SELECT ... FOR UPDATE the payer, then the payee (direction-dependent order)
//	ordered    the ledger's real code: one locking query in id order
//	serializable  no explicit locks, SERIALIZABLE isolation, retry up to 10 times
func TestLockingExperiment(t *testing.T) {
	if os.Getenv("LEDGR_EXPERIMENTS") == "" {
		t.Skip("set LEDGR_EXPERIMENTS=1")
	}
	const transfers, workers = 10_000, 50
	fmt.Printf("| variant | posted | insufficient | errors | lost updates | true balance below floor | retries | transfers/s |\n")
	fmt.Printf("|---|---|---|---|---|---|---|---|\n")
	for _, mode := range []string{"rmw", "relative", "unordered", "ordered", "serializable"} {
		s, pool, c := newStore(t)
		var retries atomic.Int64
		postFn := s.Post
		if mode != "ordered" {
			postFn = func(ctx context.Context, c string, r TransferRequest) (Transaction, error) {
				return variantPost(ctx, pool, c, r, mode, &retries)
			}
		}
		res := stress(t, s, pool, c, transfers, workers, postFn)
		lost, below := audit(t, pool, c)
		fmt.Printf("| %s | %d | %d | %s | %d | %d | %d | %.0f |\n", mode, res.posted, res.insufficient,
			errorSummary(res.other), lost, below, retries.Load(),
			float64(transfers)/res.elapsed.Seconds())
	}
}

func variantPost(ctx context.Context, pool *pgxpool.Pool, c string, r TransferRequest, mode string,
	retries *atomic.Int64) (Transaction, error) {
	opts := pgx.TxOptions{}
	attempts := 1
	if mode == "serializable" {
		opts.IsoLevel, attempts = pgx.Serializable, 10
	}
	var t Transaction
	var err error
	for i := range attempts {
		if i > 0 {
			retries.Add(1)
		}
		err = pgx.BeginTxFunc(ctx, pool, opts, func(tx pgx.Tx) error {
			var e error
			t, e = variantTx(ctx, tx, c, r, mode)
			return e
		})
		if sqlState(err) != "40001" {
			break
		}
	}
	return t, err
}

func variantTx(ctx context.Context, tx pgx.Tx, c string, r TransferRequest, mode string) (Transaction, error) {
	var payer, payee Account
	switch mode {
	case "unordered":
		var err error
		if payer, err = scanAccount(tx.QueryRow(ctx, `SELECT `+accountCols+` FROM accounts
			WHERE id = $1 FOR UPDATE`, r.PayerID)); err != nil {
			return Transaction{}, err
		}
		if payee, err = scanAccount(tx.QueryRow(ctx, `SELECT `+accountCols+` FROM accounts
			WHERE id = $1 FOR UPDATE`, r.PayeeID)); err != nil {
			return Transaction{}, err
		}
	default: // no locks
		var err error
		if payer, err = scanAccount(tx.QueryRow(ctx, `SELECT `+accountCols+` FROM accounts
			WHERE id = $1`, r.PayerID)); err != nil {
			return Transaction{}, err
		}
		if payee, err = scanAccount(tx.QueryRow(ctx, `SELECT `+accountCols+` FROM accounts
			WHERE id = $1`, r.PayeeID)); err != nil {
			return Transaction{}, err
		}
	}
	if payer.MinBalanceMinor != nil && payer.BalanceMinor-r.AmountMinor < *payer.MinBalanceMinor {
		return Transaction{}, ErrInsufficientFunds
	}
	t, err := scanTxn(tx.QueryRow(ctx, `INSERT INTO transactions
		(client_id, type, status, amount_minor, payer_id, payee_id, posted_at)
		VALUES ($1, $2, 'posted', $3, $4, $5, now()) RETURNING `+txnCols,
		c, r.Type, r.AmountMinor, r.PayerID, r.PayeeID))
	if err != nil {
		return t, err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO entries (transaction_id, account_id, amount_minor)
		VALUES ($1, $2, -$4::bigint), ($1, $3, $4::bigint)`, t.ID, r.PayerID, r.PayeeID,
		r.AmountMinor); err != nil {
		return t, err
	}
	update := `UPDATE accounts SET balance_minor = balance_minor + $2 WHERE id = $1`
	payerArg, payeeArg := -r.AmountMinor, r.AmountMinor
	if mode == "rmw" {
		update = `UPDATE accounts SET balance_minor = $2 WHERE id = $1`
		payerArg, payeeArg = payer.BalanceMinor-r.AmountMinor, payee.BalanceMinor+r.AmountMinor
	}
	if _, err := tx.Exec(ctx, update, r.PayerID, payerArg); err != nil {
		return t, err
	}
	_, err = tx.Exec(ctx, update, r.PayeeID, payeeArg)
	return t, err
}

func sqlState(err error) string {
	var pg *pgconn.PgError
	if errors.As(err, &pg) {
		return pg.Code
	}
	return ""
}

// errorSummary counts errors by SQLSTATE name.
func errorSummary(errs []error) string {
	names := map[string]string{"40P01": "deadlock", "40001": "serialization", "23514": "check"}
	counts := map[string]int{}
	for _, err := range errs {
		name := names[sqlState(err)]
		if name == "" {
			name = "other"
		}
		counts[name]++
	}
	if len(counts) == 0 {
		return "0"
	}
	var parts []string
	for k, v := range counts {
		parts = append(parts, fmt.Sprintf("%d %s", v, k))
	}
	sort.Strings(parts)
	return strings.Join(parts, ", ")
}

// audit counts accounts whose cached balance differs from their entries (lost updates) and
// user or merchant accounts whose entries sum below zero (a floor crossed in reality).
func audit(t testing.TB, pool *pgxpool.Pool, c string) (lost, below int) {
	err := pool.QueryRow(context.Background(), `
		SELECT count(*) FILTER (WHERE a.balance_minor <> s.total),
		       count(*) FILTER (WHERE a.min_balance_minor IS NOT NULL AND s.total < a.min_balance_minor)
		FROM accounts a
		JOIN (SELECT account_id, sum(amount_minor) AS total FROM entries GROUP BY account_id) s
		  ON s.account_id = a.id
		WHERE a.client_id = $1`, c).Scan(&lost, &below)
	if err != nil {
		t.Fatal(err)
	}
	return lost, below
}
