// Package auth creates API clients and finds the client behind an API key.
//
// A key is 32 random bytes, shown once. Only its SHA-256 hash is stored, so a copy of the
// database does not give anyone working keys. A plain hash (not bcrypt) is enough because
// the key is random and long: there is no dictionary to guess from.
package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// keyPrefix makes keys recognisable, for example by secret scanners in a leaked log.
const keyPrefix = "lk_"

var ErrUnknownKey = errors.New("unknown API key")

type Client struct {
	ID      string
	Name    string
	IsAdmin bool
	// Rate limit overrides; nil means the server's default.
	RatePerSec *float64
	Burst      *int
}

func hash(key string) []byte {
	h := sha256.Sum256([]byte(key))
	return h[:]
}

// Create stores a new client and returns it with its key. The key cannot be recovered later.
func Create(ctx context.Context, pool *pgxpool.Pool, name string, admin bool) (Client, string, error) {
	var b [32]byte
	rand.Read(b[:]) // never fails since Go 1.24
	key := keyPrefix + base64.RawURLEncoding.EncodeToString(b[:])
	c := Client{Name: name, IsAdmin: admin}
	err := pool.QueryRow(ctx, `INSERT INTO clients (name, key_hash, is_admin)
		VALUES ($1, $2, $3) RETURNING id`, name, hash(key), admin).Scan(&c.ID)
	return c, key, err
}

// Lookup finds the client that owns key.
func Lookup(ctx context.Context, pool *pgxpool.Pool, key string) (Client, error) {
	if !strings.HasPrefix(key, keyPrefix) {
		return Client{}, ErrUnknownKey
	}
	var c Client
	err := pool.QueryRow(ctx, `SELECT id, name, is_admin, rate_per_sec, burst FROM clients
		WHERE key_hash = $1`, hash(key)).Scan(&c.ID, &c.Name, &c.IsAdmin, &c.RatePerSec, &c.Burst)
	if errors.Is(err, pgx.ErrNoRows) {
		return c, ErrUnknownKey
	}
	return c, err
}
