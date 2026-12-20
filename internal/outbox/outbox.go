// Package outbox records events in the same database transaction as the change they
// describe (the transactional outbox pattern), so an event exists if and only if the change
// committed. A dispatcher delivers them later (package webhook).
package outbox

import (
	"context"
	"encoding/json"
	"time"

	"github.com/jackc/pgx/v5"
)

// Event is the body every webhook receives.
type Event struct {
	ID        string          `json:"id"`
	Type      string          `json:"type"`
	CreatedAt time.Time       `json:"created_at"`
	Data      json.RawMessage `json:"data"`
}

// Emit stores an event and one pending delivery per active endpoint of the client.
func Emit(ctx context.Context, tx pgx.Tx, clientID, typ string, data any) (Event, error) {
	raw, err := json.Marshal(data)
	if err != nil {
		return Event{}, err
	}
	e := Event{Type: typ, Data: raw}
	var id int64
	if err := tx.QueryRow(ctx, `INSERT INTO outbox (client_id, type, payload)
		VALUES ($1, $2, '{}') RETURNING id, event_id, created_at`, clientID, typ).Scan(
		&id, &e.ID, &e.CreatedAt); err != nil {
		return e, err
	}
	e.CreatedAt = e.CreatedAt.UTC()
	payload, err := json.Marshal(e)
	if err != nil {
		return e, err
	}
	if _, err := tx.Exec(ctx, `UPDATE outbox SET payload = $2 WHERE id = $1`, id, payload); err != nil {
		return e, err
	}
	_, err = tx.Exec(ctx, `INSERT INTO webhook_deliveries (outbox_id, endpoint_id)
		SELECT $1, id FROM webhook_endpoints WHERE client_id = $2 AND active`, id, clientID)
	return e, err
}
