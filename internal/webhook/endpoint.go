package webhook

import (
	"context"
	"errors"
	"net/url"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

var ErrNotFound = errors.New("endpoint not found")

// InvalidURLError explains why a URL cannot be an endpoint.
type InvalidURLError struct{ Reason string }

func (e *InvalidURLError) Error() string { return e.Reason }

type Endpoint struct {
	ID        string    `json:"id"`
	URL       string    `json:"url"`
	Secret    string    `json:"secret,omitempty"` // only in the response that creates it
	CreatedAt time.Time `json:"created_at"`
}

// checkURL accepts absolute http and https URLs without credentials. Where they may point
// (private addresses) is checked when connecting, not here: DNS can change after this check.
func checkURL(raw string) error {
	if len(raw) > 2048 {
		return &InvalidURLError{"url is longer than 2048 bytes"}
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return &InvalidURLError{"url must be an absolute http or https URL"}
	}
	if u.User != nil {
		return &InvalidURLError{"url must not contain credentials"}
	}
	return nil
}

// CreateEndpoint registers a URL for a client and returns it with its new secret.
func CreateEndpoint(ctx context.Context, pool *pgxpool.Pool, clientID, rawURL string) (Endpoint, error) {
	if err := checkURL(rawURL); err != nil {
		return Endpoint{}, err
	}
	e := Endpoint{URL: rawURL, Secret: NewSecret()}
	err := pool.QueryRow(ctx, `INSERT INTO webhook_endpoints (client_id, url, secret)
		VALUES ($1, $2, $3) RETURNING id, created_at`, clientID, rawURL, e.Secret).Scan(&e.ID, &e.CreatedAt)
	return e, err
}

// DeactivateEndpoint stops new events going to an endpoint. Deliveries already queued for
// it are still attempted.
func DeactivateEndpoint(ctx context.Context, pool *pgxpool.Pool, clientID, id string) error {
	tag, err := pool.Exec(ctx, `UPDATE webhook_endpoints SET active = false
		WHERE id::text = $1 AND client_id = $2 AND active`, id, clientID)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return err
}
