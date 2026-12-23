package ledger

import (
	"context"

	"github.com/jackc/pgx/v5"
)

type Mismatch struct {
	AccountID    string `json:"account_id"`
	BalanceMinor int64  `json:"balance_minor"`
	EntriesMinor int64  `json:"entries_minor"`
}

// Report is the result of checking every bookkeeping invariant at one instant.
type Report struct {
	OK                     bool       `json:"ok"`
	Accounts               int64      `json:"accounts"`
	Transactions           int64      `json:"transactions"`
	Entries                int64      `json:"entries"`
	BalancesTotalMinor     int64      `json:"balances_total_minor"` // must be 0
	MismatchedBalances     []Mismatch `json:"mismatched_balances"`
	UnbalancedTransactions []string   `json:"unbalanced_transactions"`
	BelowFloor             []string   `json:"below_floor"`
	PostedWithoutEntries   []string   `json:"posted_without_two_entries"`
	UnpostedWithEntries    []string   `json:"unposted_with_entries"`
}

// Reconcile recomputes the books from the entries and compares. It reads one snapshot
// (REPEATABLE READ, read only), so transfers committing meanwhile cannot make a correct ledger
// look wrong.
func (s *Store) Reconcile(ctx context.Context) (Report, error) {
	r := Report{MismatchedBalances: []Mismatch{}, UnbalancedTransactions: []string{},
		BelowFloor: []string{}, PostedWithoutEntries: []string{}, UnpostedWithEntries: []string{}}
	opts := pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}
	err := pgx.BeginTxFunc(ctx, s.pool, opts, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT (SELECT count(*) FROM accounts),
			(SELECT count(*) FROM transactions), (SELECT count(*) FROM entries),
			(SELECT coalesce(sum(balance_minor), 0) FROM accounts)`).Scan(
			&r.Accounts, &r.Transactions, &r.Entries, &r.BalancesTotalMinor); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `
			SELECT a.id, a.balance_minor, coalesce(s.total, 0)
			FROM accounts a
			LEFT JOIN (SELECT account_id, sum(amount_minor) AS total FROM entries
			           GROUP BY account_id) s ON s.account_id = a.id
			WHERE a.balance_minor <> coalesce(s.total, 0)`)
		if err != nil {
			return err
		}
		if r.MismatchedBalances, err = pgx.CollectRows(rows, pgx.RowToStructByPos[Mismatch]); err != nil {
			return err
		}
		lists := []struct {
			dst *[]string
			sql string
		}{
			{&r.UnbalancedTransactions, `SELECT transaction_id::text FROM entries
				GROUP BY transaction_id HAVING sum(amount_minor) <> 0`},
			{&r.BelowFloor, `SELECT id::text FROM accounts
				WHERE min_balance_minor IS NOT NULL AND balance_minor < min_balance_minor`},
			{&r.PostedWithoutEntries, `SELECT t.id::text FROM transactions t
				WHERE t.status = 'posted'
				  AND (SELECT count(*) FROM entries e WHERE e.transaction_id = t.id) <> 2`},
			{&r.UnpostedWithEntries, `SELECT DISTINCT t.id::text FROM transactions t
				JOIN entries e ON e.transaction_id = t.id WHERE t.status <> 'posted'`},
		}
		for _, l := range lists {
			rows, err := tx.Query(ctx, l.sql)
			if err != nil {
				return err
			}
			ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				return err
			}
			if ids != nil {
				*l.dst = ids
			}
		}
		return nil
	})
	r.OK = err == nil && r.BalancesTotalMinor == 0 && len(r.MismatchedBalances) == 0 &&
		len(r.UnbalancedTransactions) == 0 && len(r.BelowFloor) == 0 &&
		len(r.PostedWithoutEntries) == 0 && len(r.UnpostedWithEntries) == 0
	return r, err
}
