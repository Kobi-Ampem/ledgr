package idem

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Kobi-Ampem/ledgr/internal/db"
	"github.com/Kobi-Ampem/ledgr/internal/pgtest"
)

func TestMain(m *testing.M) { os.Exit(pgtest.Main(m)) }

func setup(t *testing.T) (*pgxpool.Pool, string) {
	ctx := context.Background()
	pool := pgtest.NewPool(t)
	if _, err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	var client string
	pool.QueryRow(ctx, `INSERT INTO clients (name, key_hash) VALUES ('c', 'h') RETURNING id`).Scan(&client)
	return pool, client
}

// raceClaim holds a first claim open, starts a second claim on the same key, checks that it
// waits, then ends the first transaction with finish and returns the second claim's result.
func raceClaim(t *testing.T, commitFirst bool) bool {
	ctx := context.Background()
	pool, client := setup(t)
	tx1, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := Claim(ctx, tx1, client, "k", Hash([]byte("a"))); !ok || err != nil {
		t.Fatalf("first claim: %v %v", ok, err)
	}
	second := make(chan bool)
	go func() {
		tx2, err := pool.Begin(ctx)
		if err != nil {
			t.Error(err)
			second <- false
			return
		}
		defer tx2.Rollback(ctx)
		ok, err := Claim(ctx, tx2, client, "k", Hash([]byte("a")))
		if err != nil {
			t.Error(err)
		}
		second <- ok
	}()
	select {
	case <-second:
		t.Fatal("second claim did not wait for the first transaction")
	case <-time.After(200 * time.Millisecond):
	}
	if commitFirst {
		Save(ctx, tx1, client, "k", 201, []byte("{}"), nil)
		tx1.Commit(ctx)
	} else {
		tx1.Rollback(ctx)
	}
	return <-second
}

func TestSecondClaimLosesWhenFirstCommits(t *testing.T) {
	if raceClaim(t, true) {
		t.Fatal("both claims won: the work would run twice")
	}
}

func TestSecondClaimWinsWhenFirstRollsBack(t *testing.T) {
	if !raceClaim(t, false) {
		t.Fatal("second claim lost to a transaction that rolled back: the key would be stuck")
	}
}

func TestGetMissingAndStored(t *testing.T) {
	ctx := context.Background()
	pool, client := setup(t)
	if s, err := Get(ctx, pool, client, "none"); s != nil || err != nil {
		t.Fatalf("%v %v", s, err)
	}
	tx, _ := pool.Begin(ctx)
	Claim(ctx, tx, client, "k", Hash([]byte("a")))
	Save(ctx, tx, client, "k", 422, []byte(`{"status":422}`), nil)
	tx.Commit(ctx)
	s, err := Get(ctx, pool, client, "k")
	if err != nil || s.StatusCode != 422 || string(s.Body) != `{"status":422}` || s.TransactionID != nil {
		t.Fatalf("%+v %v", s, err)
	}
}
