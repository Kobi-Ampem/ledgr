package api

import (
	"crypto/rand"
	"testing"

	"github.com/Kobi-Ampem/ledgr/internal/ledger"
)

// fund opens a system float and a user account and cashes amount in to the user.
func (e *env) fund(key string, amount int64) (float, user string) {
	e.t.Helper()
	float, user = e.open(key, ledger.System), e.open(key, ledger.User)
	r := e.transfer(key, ledger.TransferRequest{Type: ledger.CashIn, PayerID: float,
		PayeeID: user, AmountMinor: amount}, nil, nil)
	if r != 201 {
		e.t.Fatalf("cash in: %d", r)
	}
	return float, user
}

// transfer posts with a fresh Idempotency-Key unless hdr sets one.
func (e *env) transfer(key string, req ledger.TransferRequest, hdr map[string]string, out any) int {
	e.t.Helper()
	if hdr == nil {
		hdr = map[string]string{"Idempotency-Key": rand.Text()}
	}
	return e.do("POST", "/v1/transfers", key, req, hdr, out).StatusCode
}

func (e *env) balance(key, id string) int64 {
	e.t.Helper()
	var a ledger.Account
	e.do("GET", "/v1/accounts/"+id, key, nil, nil, &a)
	return a.BalanceMinor
}

func TestTransferAndRead(t *testing.T) {
	e := newEnv(t)
	_, alice := e.fund(e.key, 5_000)
	bob := e.open(e.key, ledger.User)
	var txn ledger.Transaction
	code := e.transfer(e.key, ledger.TransferRequest{Type: ledger.Transfer, PayerID: alice,
		PayeeID: bob, AmountMinor: 1_200, Reference: "school fees"}, nil, &txn)
	if code != 201 || txn.Status != ledger.Posted {
		t.Fatalf("%d %+v", code, txn)
	}
	if a, b := e.balance(e.key, alice), e.balance(e.key, bob); a != 3_800 || b != 1_200 {
		t.Fatalf("balances %d %d", a, b)
	}
	var got ledger.Transaction
	if r := e.do("GET", "/v1/transfers/"+txn.ID, e.key, nil, nil, &got); r.StatusCode != 200 ||
		got.ID != txn.ID || got.Reference != "school fees" {
		t.Fatalf("%d %+v", r.StatusCode, got)
	}
	if r := e.do("GET", "/v1/transfers/"+txn.ID, e.client(false), nil, nil, nil); r.StatusCode != 404 {
		t.Fatalf("another client read the transfer: %d", r.StatusCode)
	}
}

func TestTransferRefusals(t *testing.T) {
	e := newEnv(t)
	_, alice := e.fund(e.key, 100)
	bob := e.open(e.key, ledger.User)
	cases := []struct {
		req  ledger.TransferRequest
		code int
		slug string
	}{
		{ledger.TransferRequest{Type: ledger.Transfer, PayerID: alice, PayeeID: bob, AmountMinor: 101}, 422, "insufficient-funds"},
		{ledger.TransferRequest{Type: ledger.Transfer, PayerID: alice, PayeeID: bob, AmountMinor: 0}, 422, "invalid"},
		{ledger.TransferRequest{Type: ledger.Payment, PayerID: alice, PayeeID: bob, AmountMinor: 1}, 422, "invalid"},
		{ledger.TransferRequest{Type: ledger.Transfer, PayerID: alice, PayeeID: "00000000-0000-0000-0000-000000000000", AmountMinor: 1}, 404, "not-found"},
	}
	for _, c := range cases {
		var p Problem
		if code := e.transfer(e.key, c.req, nil, &p); code != c.code || p.Type != problemBase+c.slug {
			t.Errorf("%+v: %d %s, want %d %s", c.req, code, p.Type, c.code, c.slug)
		}
	}
	if e.balance(e.key, alice) != 100 {
		t.Fatal("a refused transfer moved money")
	}
}
