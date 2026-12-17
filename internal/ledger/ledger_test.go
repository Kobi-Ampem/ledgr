package ledger

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Kobi-Ampem/ledgr/internal/db"
	"github.com/Kobi-Ampem/ledgr/internal/pgtest"
)

func TestMain(m *testing.M) { os.Exit(pgtest.Main(m)) }

// newStore migrates a fresh database and returns a store and a client id.
func newStore(t testing.TB) (*Store, *pgxpool.Pool, string) {
	t.Helper()
	ctx := context.Background()
	pool := pgtest.NewPool(t)
	if _, err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	return New(pool), pool, newClient(t, pool)
}

func newClient(t testing.TB, pool *pgxpool.Pool) string {
	t.Helper()
	var id string
	err := pool.QueryRow(context.Background(), `INSERT INTO clients (name, key_hash)
		VALUES ('test', gen_random_uuid()::text::bytea) RETURNING id`).Scan(&id)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func open(t testing.TB, s *Store, client string, kind Kind) string {
	t.Helper()
	a, err := s.OpenAccount(context.Background(), client, kind, "")
	if err != nil {
		t.Fatal(err)
	}
	return a.ID
}

func balance(t testing.TB, s *Store, client, id string) int64 {
	t.Helper()
	a, err := s.Account(context.Background(), client, id)
	if err != nil {
		t.Fatal(err)
	}
	return a.BalanceMinor
}

func TestCashInThenTransfer(t *testing.T) {
	ctx := context.Background()
	s, _, c := newStore(t)
	float, alice, bob := open(t, s, c, System), open(t, s, c, User), open(t, s, c, User)
	if _, err := s.Post(ctx, c, TransferRequest{Type: CashIn, PayerID: float, PayeeID: alice,
		AmountMinor: 10_000}); err != nil {
		t.Fatal(err)
	}
	txn, err := s.Post(ctx, c, TransferRequest{Type: Transfer, PayerID: alice, PayeeID: bob,
		AmountMinor: 2_500, Reference: "rent"})
	if err != nil {
		t.Fatal(err)
	}
	if txn.Status != Posted || txn.PostedAt == nil || txn.Reference != "rent" {
		t.Fatalf("transaction %+v", txn)
	}
	for id, want := range map[string]int64{float: -10_000, alice: 7_500, bob: 2_500} {
		if got := balance(t, s, c, id); got != want {
			t.Errorf("balance %d, want %d", got, want)
		}
	}
}

func TestInsufficientFundsChangesNothing(t *testing.T) {
	ctx := context.Background()
	s, pool, c := newStore(t)
	alice, bob := open(t, s, c, User), open(t, s, c, User)
	_, err := s.Post(ctx, c, TransferRequest{Type: Transfer, PayerID: alice, PayeeID: bob,
		AmountMinor: 1})
	if !errors.Is(err, ErrInsufficientFunds) {
		t.Fatalf("got %v", err)
	}
	var n int
	pool.QueryRow(ctx, "SELECT (SELECT count(*) FROM transactions) + (SELECT count(*) FROM entries)").Scan(&n)
	if n != 0 {
		t.Fatalf("%d rows written", n)
	}
}

func TestTypeMustMatchAccountKinds(t *testing.T) {
	ctx := context.Background()
	s, _, c := newStore(t)
	float, alice, shop := open(t, s, c, System), open(t, s, c, User), open(t, s, c, Merchant)
	s.Post(ctx, c, TransferRequest{Type: CashIn, PayerID: float, PayeeID: alice, AmountMinor: 500})
	bad := []TransferRequest{
		{Type: Transfer, PayerID: alice, PayeeID: shop, AmountMinor: 1}, // to a merchant: PAYMENT
		{Type: CashIn, PayerID: alice, PayeeID: float, AmountMinor: 1},  // reversed
		{Type: Payment, PayerID: float, PayeeID: shop, AmountMinor: 1},  // system pays merchant
	}
	for _, r := range bad {
		var inv *InvalidError
		if _, err := s.Post(ctx, c, r); !errors.As(err, &inv) {
			t.Errorf("%s from %s: got %v", r.Type, r.PayerID, err)
		}
	}
	if _, err := s.Post(ctx, c, TransferRequest{Type: Payment, PayerID: alice, PayeeID: shop,
		AmountMinor: 200}); err != nil {
		t.Fatal(err)
	}
}

func TestValidate(t *testing.T) {
	a, b := "00000000-0000-0000-0000-000000000001", "00000000-0000-0000-0000-000000000002"
	bad := []TransferRequest{
		{Type: "GIFT", PayerID: a, PayeeID: b, AmountMinor: 1},
		{Type: Transfer, PayerID: a, PayeeID: b, AmountMinor: 0},
		{Type: Transfer, PayerID: a, PayeeID: b, AmountMinor: -5},
		{Type: Transfer, PayerID: a, PayeeID: b, AmountMinor: MaxAmount + 1},
		{Type: Transfer, PayerID: a, PayeeID: a, AmountMinor: 1},
		{Type: Transfer, PayerID: "x", PayeeID: b, AmountMinor: 1},
	}
	for _, r := range bad {
		if r.Validate() == nil {
			t.Errorf("accepted %+v", r)
		}
	}
	if err := (TransferRequest{Type: Transfer, PayerID: a, PayeeID: b, AmountMinor: MaxAmount}).Validate(); err != nil {
		t.Error(err)
	}
}

func TestAnotherClientsAccountIsNotFound(t *testing.T) {
	ctx := context.Background()
	s, pool, c := newStore(t)
	other := newClient(t, pool)
	float, alice := open(t, s, c, System), open(t, s, other, User)
	_, err := s.Post(ctx, c, TransferRequest{Type: CashIn, PayerID: float, PayeeID: alice,
		AmountMinor: 1})
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("got %v", err)
	}
	if _, err := s.Account(ctx, c, alice); !errors.Is(err, ErrNotFound) {
		t.Fatalf("read another client's account: %v", err)
	}
}
