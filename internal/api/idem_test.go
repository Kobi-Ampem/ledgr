package api

import (
	"testing"

	"github.com/Kobi-Ampem/ledgr/internal/ledger"
)

func TestRetryReplaysTheFirstResponse(t *testing.T) {
	e := newEnv(t)
	_, alice := e.fund(e.key, 1_000)
	bob := e.open(e.key, ledger.User)
	req := ledger.TransferRequest{Type: ledger.Transfer, PayerID: alice, PayeeID: bob, AmountMinor: 300}
	hdr := map[string]string{"Idempotency-Key": "order-17"}
	var first, second ledger.Transaction
	r1 := e.do("POST", "/v1/transfers", e.key, req, hdr, &first)
	r2 := e.do("POST", "/v1/transfers", e.key, req, hdr, &second)
	if r1.StatusCode != 201 || r2.StatusCode != 201 || first.ID != second.ID {
		t.Fatalf("%d %d %s %s", r1.StatusCode, r2.StatusCode, first.ID, second.ID)
	}
	if r1.Header.Get("Idempotent-Replayed") != "" || r2.Header.Get("Idempotent-Replayed") != "true" {
		t.Fatal("replay header wrong")
	}
	if r2.Header.Get("Location") != "/v1/transfers/"+first.ID {
		t.Fatalf("replayed Location %q", r2.Header.Get("Location"))
	}
	// The same JSON with different spacing and field order is the same request.
	body := `{ "amount_minor": 300, "payee_id": "` + bob + `", "type": "TRANSFER", "payer_id": "` + alice + `" }`
	if r := e.do("POST", "/v1/transfers", e.key, body, hdr, nil); r.StatusCode != 201 {
		t.Fatalf("reordered body: %d", r.StatusCode)
	}
	if e.balance(e.key, alice) != 700 {
		t.Fatalf("money moved more than once: alice has %d", e.balance(e.key, alice))
	}
}

func TestKeyReusedForADifferentRequest(t *testing.T) {
	e := newEnv(t)
	_, alice := e.fund(e.key, 1_000)
	bob := e.open(e.key, ledger.User)
	hdr := map[string]string{"Idempotency-Key": "k"}
	e.transfer(e.key, ledger.TransferRequest{Type: ledger.Transfer, PayerID: alice, PayeeID: bob, AmountMinor: 1}, hdr, nil)
	var p Problem
	code := e.transfer(e.key, ledger.TransferRequest{Type: ledger.Transfer, PayerID: alice, PayeeID: bob, AmountMinor: 2}, hdr, &p)
	if code != 422 || p.Type != problemBase+"idempotency-key-reused" {
		t.Fatalf("%d %+v", code, p)
	}
}

func TestRefusalIsReplayedEvenAfterFunding(t *testing.T) {
	e := newEnv(t)
	float, alice := e.fund(e.key, 100)
	bob := e.open(e.key, ledger.User)
	req := ledger.TransferRequest{Type: ledger.Transfer, PayerID: alice, PayeeID: bob, AmountMinor: 500}
	hdr := map[string]string{"Idempotency-Key": "pay-bob"}
	if code := e.transfer(e.key, req, hdr, nil); code != 422 {
		t.Fatalf("first: %d", code)
	}
	e.transfer(e.key, ledger.TransferRequest{Type: ledger.CashIn, PayerID: float, PayeeID: alice, AmountMinor: 1_000}, nil, nil)
	// The key's answer was "insufficient funds"; a new attempt needs a new key.
	var p Problem
	if code := e.transfer(e.key, req, hdr, &p); code != 422 || p.Type != problemBase+"insufficient-funds" {
		t.Fatalf("replay: %d %+v", code, p)
	}
	if code := e.transfer(e.key, req, map[string]string{"Idempotency-Key": "pay-bob-2"}, nil); code != 201 {
		t.Fatalf("new key: %d", code)
	}
}

func TestKeyRequiredAndPerClient(t *testing.T) {
	e := newEnv(t)
	_, alice := e.fund(e.key, 100)
	bob := e.open(e.key, ledger.User)
	req := ledger.TransferRequest{Type: ledger.Transfer, PayerID: alice, PayeeID: bob, AmountMinor: 10}
	var p Problem
	if r := e.do("POST", "/v1/transfers", e.key, req, nil, &p); r.StatusCode != 400 ||
		p.Type != problemBase+"idempotency-key-required" {
		t.Fatalf("no key: %d %+v", r.StatusCode, p)
	}
	other := e.client(false)
	_, carol := e.fund(other, 100)
	dave := e.open(other, ledger.User)
	hdr := map[string]string{"Idempotency-Key": "same"}
	if code := e.transfer(e.key, req, hdr, nil); code != 201 {
		t.Fatal(code)
	}
	// Another client's identical key is a different key.
	if code := e.transfer(other, ledger.TransferRequest{Type: ledger.Transfer, PayerID: carol, PayeeID: dave, AmountMinor: 10}, hdr, nil); code != 201 {
		t.Fatalf("other client: %d", code)
	}
}
