package ledger

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/Kobi-Ampem/ledgr/internal/outbox"
)

func addEndpoint(t *testing.T, s *Store, client string, active bool) {
	t.Helper()
	if _, err := s.pool.Exec(context.Background(), `INSERT INTO webhook_endpoints
		(client_id, url, secret, active) VALUES ($1, 'http://x', 's', $2)`, client, active); err != nil {
		t.Fatal(err)
	}
}

func TestPostEmitsOneEventWithDeliveries(t *testing.T) {
	ctx := context.Background()
	s, pool, c := newStore(t)
	addEndpoint(t, s, c, true)
	addEndpoint(t, s, c, true)
	addEndpoint(t, s, c, false)
	float, alice := open(t, s, c, System), open(t, s, c, User)
	txn, err := s.Post(ctx, c, TransferRequest{Type: CashIn, PayerID: float, PayeeID: alice, AmountMinor: 50})
	if err != nil {
		t.Fatal(err)
	}
	var payload []byte
	var deliveries int
	pool.QueryRow(ctx, `SELECT payload, (SELECT count(*) FROM webhook_deliveries d WHERE d.outbox_id = o.id)
		FROM outbox o`).Scan(&payload, &deliveries)
	var e outbox.Event
	if err := json.Unmarshal(payload, &e); err != nil {
		t.Fatal(err)
	}
	var data Transaction
	json.Unmarshal(e.Data, &data)
	if e.Type != "transfer.posted" || e.ID == "" || data.ID != txn.ID || data.AmountMinor != 50 {
		t.Fatalf("event %+v data %+v", e, data)
	}
	if deliveries != 2 {
		t.Fatalf("%d deliveries, want 2 (inactive endpoint skipped)", deliveries)
	}
}

func TestNoEventWithoutTheChange(t *testing.T) {
	ctx := context.Background()
	s, pool, c := newStore(t)
	addEndpoint(t, s, c, true)
	alice, bob := open(t, s, c, User), open(t, s, c, User)
	// Refused: nothing written, no event.
	if _, err := s.Post(ctx, c, TransferRequest{Type: Transfer, PayerID: alice, PayeeID: bob, AmountMinor: 5}); err == nil {
		t.Fatal("expected insufficient funds")
	}
	// Posted, then the surrounding transaction fails: the event goes with it.
	float := open(t, s, c, System)
	boom := errors.New("boom")
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := PostTx(ctx, tx, c, TransferRequest{Type: CashIn, PayerID: float, PayeeID: alice, AmountMinor: 5}); err != nil {
			return err
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatal(err)
	}
	var n int
	pool.QueryRow(ctx, "SELECT (SELECT count(*) FROM outbox) + (SELECT count(*) FROM webhook_deliveries)").Scan(&n)
	if n != 0 {
		t.Fatalf("%d outbox rows without a committed change", n)
	}
}
