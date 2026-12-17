package ledger

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"pgregory.net/rapid"
)

// TestLedgerMatchesModel posts random sequences of transfers, valid and invalid, and checks
// that a plain in-memory model agrees with the database on every outcome and balance, and
// that the bookkeeping invariants hold after every step.
func TestLedgerMatchesModel(t *testing.T) {
	ctx := context.Background()
	s, pool, _ := newStore(t)
	rapid.Check(t, func(rt *rapid.T) {
		c := newClient(t, pool) // a fresh client per run keeps runs independent
		kinds := []Kind{System, User, User, User, Merchant}
		ids := make([]string, len(kinds))
		model := map[string]int64{}
		for i, k := range kinds {
			ids[i] = open(t, s, c, k)
			model[ids[i]] = 0
		}
		types := []Type{Transfer, CashOut, CashIn, Payment, Debit}
		steps := rapid.IntRange(1, 40).Draw(rt, "steps")
		for range steps {
			typ := rapid.SampledFrom(types).Draw(rt, "type")
			// Mostly accounts of the right kinds for the type, so most steps move money;
			// sometimes any two accounts, to exercise the refusals.
			var p, q int
			// rapid favours edge values (0 and 9 here), so the rare branch is a middle value.
			if rapid.IntRange(0, 9).Draw(rt, "anyPair") == 5 {
				p = rapid.IntRange(0, len(ids)-1).Draw(rt, "payer")
				q = rapid.IntRange(0, len(ids)-1).Draw(rt, "payee")
			} else {
				p = rapid.SampledFrom(ofKind(kinds, allowed[typ][0])).Draw(rt, "payer")
				q = rapid.SampledFrom(ofKind(kinds, allowed[typ][1])).Draw(rt, "payee")
			}
			req := TransferRequest{
				Type:        typ,
				PayerID:     ids[p],
				PayeeID:     ids[q],
				AmountMinor: rapid.Int64Range(1, 50_000).Draw(rt, "amount"),
			}
			if rapid.IntRange(0, 19).Draw(rt, "badAmount") == 7 {
				req.AmountMinor = rapid.Int64Range(-10, 0).Draw(rt, "amount")
			}
			_, err := s.Post(ctx, c, req)

			// What the model expects.
			want := error(nil)
			k := allowed[req.Type]
			switch {
			case req.AmountMinor <= 0 || p == q || kinds[p] != k[0] || kinds[q] != k[1]:
				want = &InvalidError{}
			case kinds[p] != System && model[ids[p]] < req.AmountMinor:
				want = ErrInsufficientFunds
			}
			var inv *InvalidError
			switch {
			case want == nil && err != nil:
				rt.Fatalf("%+v: unexpected error %v", req, err)
			case want == ErrInsufficientFunds && !errors.Is(err, ErrInsufficientFunds):
				rt.Fatalf("%+v: want insufficient funds, got %v", req, err)
			case want != nil && want != ErrInsufficientFunds && !errors.As(err, &inv):
				rt.Fatalf("%+v: want invalid, got %v", req, err)
			}
			if err == nil {
				model[req.PayerID] -= req.AmountMinor
				model[req.PayeeID] += req.AmountMinor
			}
			checkInvariants(rt, pool, c, model)
		}
	})
}

// ofKind returns the indexes of the accounts of one kind.
func ofKind(kinds []Kind, k Kind) []int {
	var out []int
	for i, kk := range kinds {
		if kk == k {
			out = append(out, i)
		}
	}
	return out
}

// checkInvariants checks one client's books against the model and the double-entry rules.
func checkInvariants(rt *rapid.T, pool *pgxpool.Pool, client string, model map[string]int64) {
	ctx := context.Background()
	rows, err := pool.Query(ctx, `
		SELECT a.id, a.balance_minor, coalesce(sum(e.amount_minor), 0), a.min_balance_minor
		FROM accounts a LEFT JOIN entries e ON e.account_id = a.id
		WHERE a.client_id = $1 GROUP BY a.id`, client)
	if err != nil {
		rt.Fatal(err)
	}
	defer rows.Close()
	var total int64
	for rows.Next() {
		var id string
		var bal, sum int64
		var floor *int64
		if err := rows.Scan(&id, &bal, &sum, &floor); err != nil {
			rt.Fatal(err)
		}
		if bal != sum {
			rt.Fatalf("account %s: cached balance %d, entries sum %d", id, bal, sum)
		}
		if bal != model[id] {
			rt.Fatalf("account %s: balance %d, model %d", id, bal, model[id])
		}
		if floor != nil && bal < *floor {
			rt.Fatalf("account %s: balance %d below floor %d", id, bal, *floor)
		}
		total += bal
	}
	if total != 0 {
		rt.Fatalf("balances sum to %d, not 0", total)
	}
	var unbalanced int
	pool.QueryRow(ctx, `SELECT count(*) FROM (SELECT transaction_id FROM entries
		GROUP BY transaction_id HAVING sum(amount_minor) <> 0) x`).Scan(&unbalanced)
	if unbalanced != 0 {
		rt.Fatalf("%d unbalanced transactions", unbalanced)
	}
}
