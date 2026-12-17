package db

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Kobi-Ampem/ledgr/internal/pgtest"
)

// fixture migrates a fresh database and returns two user accounts and a system account.
func fixture(t *testing.T) (pool *pgxpool.Pool, a, b, sys string) {
	t.Helper()
	ctx := context.Background()
	pool = pgtest.NewPool(t)
	if _, err := Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	var client string
	if err := pool.QueryRow(ctx, `INSERT INTO clients (name, key_hash) VALUES ('c', 'h')
		RETURNING id`).Scan(&client); err != nil {
		t.Fatal(err)
	}
	open := func(kind string, floor any) string {
		var id string
		if err := pool.QueryRow(ctx, `INSERT INTO accounts (client_id, kind, min_balance_minor)
			VALUES ($1, $2, $3) RETURNING id`, client, kind, floor).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	return pool, open("user", 0), open("user", 0), open("system", nil)
}

// post inserts a transaction with the given entries in one database transaction.
func post(ctx context.Context, pool *pgxpool.Pool, payer, payee string, entries map[string]int64) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var txn string
	if err := tx.QueryRow(ctx, `INSERT INTO transactions
		(client_id, type, status, amount_minor, payer_id, payee_id, posted_at)
		SELECT client_id, 'TRANSFER', 'posted', 100, $1, $2, now() FROM accounts WHERE id = $1
		RETURNING id`, payer, payee).Scan(&txn); err != nil {
		return err
	}
	for acct, amt := range entries {
		if _, err := tx.Exec(ctx, `INSERT INTO entries (transaction_id, account_id, amount_minor)
			VALUES ($1, $2, $3)`, txn, acct, amt); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE accounts SET balance_minor = balance_minor + $2
			WHERE id = $1`, acct, amt); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

func code(err error) string {
	var pg *pgconn.PgError
	if errors.As(err, &pg) {
		return pg.Code
	}
	return ""
}

func TestBalancedTransactionCommits(t *testing.T) {
	ctx := context.Background()
	pool, a, _, sys := fixture(t)
	if err := post(ctx, pool, sys, a, map[string]int64{sys: -100, a: 100}); err != nil {
		t.Fatal(err)
	}
}

func TestUnbalancedTransactionIsRejectedAtCommit(t *testing.T) {
	ctx := context.Background()
	pool, a, _, sys := fixture(t)
	err := post(ctx, pool, sys, a, map[string]int64{sys: -100, a: 90})
	if code(err) != "23514" {
		t.Fatalf("want check_violation at commit, got %v", err)
	}
	var n int
	pool.QueryRow(ctx, "SELECT count(*) FROM entries").Scan(&n)
	if n != 0 {
		t.Fatalf("%d entries left behind", n)
	}
}

func TestFloorIsEnforcedByTheDatabase(t *testing.T) {
	ctx := context.Background()
	pool, a, b, _ := fixture(t)
	err := post(ctx, pool, a, b, map[string]int64{a: -1, b: 1})
	if code(err) != "23514" {
		t.Fatalf("want check_violation for an overdraft, got %v", err)
	}
}

func TestSystemAccountHasNoFloor(t *testing.T) {
	ctx := context.Background()
	pool, a, _, sys := fixture(t)
	if err := post(ctx, pool, sys, a, map[string]int64{sys: -5000, a: 5000}); err != nil {
		t.Fatal(err)
	}
	var bal int64
	pool.QueryRow(ctx, "SELECT balance_minor FROM accounts WHERE id = $1", sys).Scan(&bal)
	if bal != -5000 {
		t.Fatalf("system balance %d", bal)
	}
}

func TestEntriesAreAppendOnly(t *testing.T) {
	ctx := context.Background()
	pool, a, _, sys := fixture(t)
	if err := post(ctx, pool, sys, a, map[string]int64{sys: -100, a: 100}); err != nil {
		t.Fatal(err)
	}
	for _, sql := range []string{"UPDATE entries SET amount_minor = 1", "DELETE FROM entries"} {
		if _, err := pool.Exec(ctx, sql); code(err) != "42501" {
			t.Errorf("%s: want insufficient_privilege, got %v", sql, err)
		}
	}
}
