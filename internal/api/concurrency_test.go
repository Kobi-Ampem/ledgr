package api

import (
	"context"
	"sync"
	"testing"

	"github.com/Kobi-Ampem/ledgr/internal/ledger"
)

// TestConcurrentReplaysPostOnce fires 1,000 requests with one key from 50 goroutines at once.
// Exactly one may post; all must get the same transfer back. Whether requests overlap inside
// the claim depends on timing (the idem package tests that race deterministically); this
// test checks the whole path end to end.
func TestConcurrentReplaysPostOnce(t *testing.T) {
	const requests, workers = 1000, 50
	e := newEnv(t)
	_, alice := e.fund(e.key, 10_000)
	bob := e.open(e.key, ledger.User)
	req := ledger.TransferRequest{Type: ledger.Transfer, PayerID: alice, PayeeID: bob, AmountMinor: 700}
	hdr := map[string]string{"Idempotency-Key": "flaky-network-retry"}

	type result struct {
		code     int
		id       string
		replayed bool
	}
	results := make(chan result, requests)
	jobs := make(chan struct{}, requests)
	for range requests {
		jobs <- struct{}{}
	}
	close(jobs)
	var wg sync.WaitGroup
	for range workers {
		wg.Go(func() {
			for range jobs {
				var txn ledger.Transaction
				r := e.do("POST", "/v1/transfers", e.key, req, hdr, &txn)
				results <- result{r.StatusCode, txn.ID, r.Header.Get("Idempotent-Replayed") == "true"}
			}
		})
	}
	wg.Wait()
	close(results)

	ids := map[string]int{}
	fresh := 0
	for res := range results {
		if res.code != 201 {
			t.Fatalf("status %d", res.code)
		}
		ids[res.id]++
		if !res.replayed {
			fresh++
		}
	}
	if len(ids) != 1 || fresh != 1 {
		t.Fatalf("%d distinct transfers, %d fresh responses; want 1 and 1", len(ids), fresh)
	}
	var n int
	e.pool.QueryRow(context.Background(), "SELECT count(*) FROM transactions WHERE type = 'TRANSFER'").Scan(&n)
	if n != 1 || e.balance(e.key, alice) != 9_300 {
		t.Fatalf("%d transfers stored, alice has %d", n, e.balance(e.key, alice))
	}
}
