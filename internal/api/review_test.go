package api

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/Kobi-Ampem/ledgr/internal/ledger"
	"github.com/Kobi-Ampem/ledgr/internal/scorer"
)

// fixedScorer answers every transfer with one verdict, or fails.
type fixedScorer struct {
	verdict scorer.Verdict
	fail    bool
	calls   atomic.Int64
	last    atomic.Pointer[scorer.Event]
}

func (f *fixedScorer) Score(_ context.Context, e scorer.Event) (scorer.Decision, error) {
	f.calls.Add(1)
	f.last.Store(&e)
	if f.fail {
		return scorer.Decision{}, errors.New("connection refused")
	}
	return scorer.Decision{TxnID: e.TxnID, Score: 0.9, Decision: f.verdict, Threshold: 0.5,
		ModelVersion: "test-1", Reasons: []string{"drains the balance"}}, nil
}

// setupReview funds alice with 1,000 and opens bob, with the scorer installed afterwards.
func setupReview(t *testing.T, s *fixedScorer) (e *env, alice, bob string) {
	e = newEnv(t)
	_, alice = e.fund(e.key, 1_000)
	bob = e.open(e.key, ledger.User)
	e.server.Scorer = s
	return e, alice, bob
}

func TestScorerVerdicts(t *testing.T) {
	cases := []struct {
		scorer *fixedScorer
		status ledger.Status
	}{
		{&fixedScorer{verdict: scorer.Allow}, ledger.Posted},
		{&fixedScorer{verdict: scorer.Review}, ledger.PendingReview},
		{&fixedScorer{verdict: scorer.Block}, ledger.Rejected},
		{&fixedScorer{fail: true}, ledger.PendingReview}, // never allow on failure
	}
	for _, c := range cases {
		e, alice, bob := setupReview(t, c.scorer)
		var txn ledger.Transaction
		code := e.transfer(e.key, ledger.TransferRequest{Type: ledger.Transfer, PayerID: alice,
			PayeeID: bob, AmountMinor: 400}, nil, &txn)
		if code != 201 || txn.Status != c.status {
			t.Errorf("%+v: %d %s, want %s", c.scorer.verdict, code, txn.Status, c.status)
			continue
		}
		wantAlice := int64(1_000)
		if c.status == ledger.Posted {
			wantAlice = 600
		}
		if got := e.balance(e.key, alice); got != wantAlice {
			t.Errorf("%s: alice has %d, want %d", c.status, got, wantAlice)
		}
		ev := c.scorer.last.Load()
		if ev.TxnID != txn.ID || ev.Payer.BalanceBeforeMinor != 1_000 || ev.Payer.BalanceAfterMinor != 600 ||
			ev.Payee.BalanceAfterMinor != 400 || ev.Type != "TRANSFER" {
			t.Errorf("scorer saw %+v", ev)
		}
		var decision, model string
		e.pool.QueryRow(context.Background(), `SELECT decision, model_version FROM transfer_scores
			WHERE transaction_id = $1`, txn.ID).Scan(&decision, &model)
		if c.scorer.fail && (decision != "review" || model != "unavailable") {
			t.Errorf("failure recorded as %s/%s", decision, model)
		}
	}
}

func TestApproveAndReject(t *testing.T) {
	s := &fixedScorer{verdict: scorer.Review}
	e, alice, bob := setupReview(t, s)
	admin := e.client(true)
	held := func(amount int64) string {
		var txn ledger.Transaction
		e.transfer(e.key, ledger.TransferRequest{Type: ledger.Transfer, PayerID: alice, PayeeID: bob, AmountMinor: amount}, nil, &txn)
		return txn.ID
	}
	a, b := held(300), held(900) // together more than alice has
	if r := e.do("POST", "/v1/transfers/"+a+"/approve", e.key, nil, nil, nil); r.StatusCode != 403 {
		t.Fatalf("non-operator approved: %d", r.StatusCode)
	}
	var txn ledger.Transaction
	if r := e.do("POST", "/v1/transfers/"+a+"/approve", admin, nil, nil, &txn); r.StatusCode != 200 ||
		txn.Status != ledger.Posted || txn.PostedAt == nil {
		t.Fatalf("approve: %d %+v", r.StatusCode, txn)
	}
	if e.balance(e.key, alice) != 700 || e.balance(e.key, bob) != 300 {
		t.Fatal("approval did not move the money")
	}
	if r := e.do("POST", "/v1/transfers/"+a+"/approve", admin, nil, nil, nil); r.StatusCode != 409 {
		t.Fatalf("second approval: %d", r.StatusCode)
	}
	// b no longer fits: approval is refused and b stays pending.
	var p Problem
	if r := e.do("POST", "/v1/transfers/"+b+"/approve", admin, nil, nil, &p); r.StatusCode != 422 ||
		p.Type != problemBase+"insufficient-funds" {
		t.Fatalf("approve beyond funds: %d %+v", r.StatusCode, p)
	}
	if r := e.do("POST", "/v1/transfers/"+b+"/reject", admin, nil, nil, &txn); r.StatusCode != 200 ||
		txn.Status != ledger.Rejected {
		t.Fatalf("reject: %d %+v", r.StatusCode, txn)
	}
	if e.balance(e.key, alice) != 700 {
		t.Fatal("rejection moved money")
	}
}

func TestReplayDoesNotScoreAgain(t *testing.T) {
	s := &fixedScorer{verdict: scorer.Allow}
	e, alice, bob := setupReview(t, s)
	req := ledger.TransferRequest{Type: ledger.Transfer, PayerID: alice, PayeeID: bob, AmountMinor: 1}
	hdr := map[string]string{"Idempotency-Key": "once"}
	e.transfer(e.key, req, hdr, nil)
	e.transfer(e.key, req, hdr, nil)
	if n := s.calls.Load(); n != 1 {
		t.Fatalf("scorer called %d times", n)
	}
}

func TestReconcileEndpoint(t *testing.T) {
	e := newEnv(t)
	e.fund(e.key, 100)
	if r := e.do("GET", "/v1/admin/reconcile", e.key, nil, nil, nil); r.StatusCode != 403 {
		t.Fatalf("non-operator: %d", r.StatusCode)
	}
	var rep ledger.Report
	if r := e.do("GET", "/v1/admin/reconcile", e.client(true), nil, nil, &rep); r.StatusCode != 200 || !rep.OK {
		t.Fatalf("%d %+v", r.StatusCode, rep)
	}
}
