package ledger

import (
	"context"
	"testing"
)

func TestReconcile(t *testing.T) {
	ctx := context.Background()
	s, pool, c := newStore(t)
	float, alice, bob := open(t, s, c, System), open(t, s, c, User), open(t, s, c, User)
	s.Post(ctx, c, TransferRequest{Type: CashIn, PayerID: float, PayeeID: alice, AmountMinor: 500})
	s.Post(ctx, c, TransferRequest{Type: Transfer, PayerID: alice, PayeeID: bob, AmountMinor: 200})
	r, err := s.Reconcile(ctx)
	if err != nil || !r.OK || r.Accounts != 3 || r.Transactions != 2 || r.Entries != 4 {
		t.Fatalf("clean books: %+v %v", r, err)
	}

	// A cached balance edited by hand (as a careless manual fix would).
	pool.Exec(ctx, `UPDATE accounts SET balance_minor = balance_minor + 50 WHERE id = $1`, bob)
	// A "posted" transaction with no entries.
	var ghost string
	pool.QueryRow(ctx, `INSERT INTO transactions (client_id, type, status, amount_minor, payer_id, payee_id, posted_at)
		VALUES ($1, 'TRANSFER', 'posted', 10, $2, $3, now()) RETURNING id`, c, alice, bob).Scan(&ghost)
	r, err = s.Reconcile(ctx)
	if err != nil || r.OK {
		t.Fatalf("broken books passed: %+v %v", r, err)
	}
	if len(r.MismatchedBalances) != 1 || r.MismatchedBalances[0].AccountID != bob ||
		r.MismatchedBalances[0].BalanceMinor != 250 || r.MismatchedBalances[0].EntriesMinor != 200 {
		t.Errorf("mismatches %+v", r.MismatchedBalances)
	}
	if r.BalancesTotalMinor != 50 {
		t.Errorf("total %d", r.BalancesTotalMinor)
	}
	if len(r.PostedWithoutEntries) != 1 || r.PostedWithoutEntries[0] != ghost {
		t.Errorf("posted without entries %v", r.PostedWithoutEntries)
	}
}
