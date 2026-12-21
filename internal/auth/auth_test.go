package auth

import (
	"bytes"
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/Kobi-Ampem/ledgr/internal/db"
	"github.com/Kobi-Ampem/ledgr/internal/pgtest"
)

func TestMain(m *testing.M) { os.Exit(pgtest.Main(m)) }

func TestCreateAndLookup(t *testing.T) {
	ctx := context.Background()
	pool := pgtest.NewPool(t)
	if _, err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	c, key, err := Create(ctx, pool, "shop", true)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(key, "lk_") || len(key) != 3+43 {
		t.Fatalf("key %q", key)
	}
	got, err := Lookup(ctx, pool, key)
	if err != nil || got.ID != c.ID || got.Name != c.Name || got.IsAdmin != c.IsAdmin {
		t.Fatalf("lookup %+v, %v; want %+v", got, err, c)
	}
	for _, bad := range []string{"", "lk_", key + "x", "xx" + key[2:], strings.ToUpper(key)} {
		if _, err := Lookup(ctx, pool, bad); !errors.Is(err, ErrUnknownKey) {
			t.Errorf("Lookup(%q): %v", bad, err)
		}
	}
	var stored []byte
	pool.QueryRow(ctx, "SELECT key_hash FROM clients WHERE id = $1", c.ID).Scan(&stored)
	if bytes.Contains(stored, []byte(key)) || len(stored) != 32 {
		t.Fatalf("stored %d bytes; the key itself must not be stored", len(stored))
	}
	_, key2, _ := Create(ctx, pool, "shop", false)
	if key2 == key {
		t.Fatal("two clients got the same key")
	}
}
