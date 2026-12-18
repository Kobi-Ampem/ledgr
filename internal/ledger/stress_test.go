package ledger

import (
	"context"
	"errors"
	"math/rand/v2"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// TestConcurrentTransfers runs 10,000 random transfers from 50 workers over a few hot
// accounts and checks that nothing was lost: every balance equals the sum of its entries
// and the replay of the successful transfers, no floor was crossed, the books sum to zero,
// and the only refusals are insufficient funds.
func TestConcurrentTransfers(t *testing.T) {
	if testing.Short() {
		t.Skip("10,000 transfers")
	}
	const transfers, workers = 10_000, 50
	s, pool, c := newStore(t)
	res := stress(t, s, pool, c, transfers, workers, s.Post)
	t.Logf("%d posted, %d insufficient funds, %.0f transfers/s",
		res.posted, res.insufficient, float64(transfers)/res.elapsed.Seconds())
	if len(res.other) > 0 {
		t.Fatalf("%d unexpected errors, first: %v", len(res.other), res.other[0])
	}
	checkBooks(t, pool, c, res.expected)
}

type stressResult struct {
	posted, insufficient int
	other                []error
	expected             map[string]int64 // balances replayed from the successful transfers
	elapsed              time.Duration
}

// stress opens a system float, 8 users and 2 merchants, funds the users, then has workers
// post random transfers between them with postFn.
func stress(t testing.TB, s *Store, pool *pgxpool.Pool, c string, n, workers int,
	postFn func(context.Context, string, TransferRequest) (Transaction, error)) stressResult {
	ctx := context.Background()
	float := open(t, s, c, System)
	var users, merchants []string
	for range 8 {
		users = append(users, open(t, s, c, User))
	}
	for range 2 {
		merchants = append(merchants, open(t, s, c, Merchant))
	}
	expected := map[string]int64{float: 0}
	for _, u := range users {
		if _, err := s.Post(ctx, c, TransferRequest{Type: CashIn, PayerID: float, PayeeID: u,
			AmountMinor: 20_000}); err != nil {
			t.Fatal(err)
		}
		expected[float] -= 20_000
		expected[u] = 20_000
	}
	for _, m := range merchants {
		expected[m] = 0
	}

	jobs := make(chan TransferRequest, n)
	rng := rand.New(rand.NewPCG(1, 2))
	for range n {
		u := users[rng.IntN(len(users))]
		amt := int64(1 + rng.IntN(3_000))
		var r TransferRequest
		switch rng.IntN(4) {
		case 0, 1:
			v := users[rng.IntN(len(users))]
			for v == u {
				v = users[rng.IntN(len(users))]
			}
			r = TransferRequest{Type: Transfer, PayerID: u, PayeeID: v, AmountMinor: amt}
		case 2:
			r = TransferRequest{Type: Payment, PayerID: u, PayeeID: merchants[rng.IntN(2)], AmountMinor: amt}
		case 3:
			r = TransferRequest{Type: CashIn, PayerID: float, PayeeID: u, AmountMinor: amt}
		}
		jobs <- r
	}
	close(jobs)

	var mu sync.Mutex
	var res stressResult
	var wg sync.WaitGroup
	start := time.Now()
	for range workers {
		wg.Go(func() {
			for r := range jobs {
				_, err := postFn(ctx, c, r)
				mu.Lock()
				switch {
				case err == nil:
					res.posted++
					expected[r.PayerID] -= r.AmountMinor
					expected[r.PayeeID] += r.AmountMinor
				case errors.Is(err, ErrInsufficientFunds):
					res.insufficient++
				default:
					res.other = append(res.other, err)
				}
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	res.elapsed = time.Since(start)
	res.expected = expected
	return res
}

// checkBooks checks one client's balances against expected and the double-entry rules.
func checkBooks(t testing.TB, pool *pgxpool.Pool, c string, expected map[string]int64) {
	t.Helper()
	rows, err := pool.Query(context.Background(), `
		SELECT a.id, a.balance_minor, coalesce(sum(e.amount_minor), 0), a.min_balance_minor
		FROM accounts a LEFT JOIN entries e ON e.account_id = a.id
		WHERE a.client_id = $1 GROUP BY a.id`, c)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var total int64
	for rows.Next() {
		var id string
		var bal, sum int64
		var floor *int64
		rows.Scan(&id, &bal, &sum, &floor)
		if bal != sum || bal != expected[id] {
			t.Errorf("account %s: balance %d, entries %d, expected %d", id, bal, sum, expected[id])
		}
		if floor != nil && bal < *floor {
			t.Errorf("account %s below its floor: %d", id, bal)
		}
		total += bal
	}
	if total != 0 {
		t.Errorf("books sum to %d", total)
	}
}
