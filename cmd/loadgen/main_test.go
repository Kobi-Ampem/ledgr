package main

import (
	"context"
	"io"
	"log/slog"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/Kobi-Ampem/ledgr/internal/api"
	"github.com/Kobi-Ampem/ledgr/internal/auth"
	"github.com/Kobi-Ampem/ledgr/internal/db"
	"github.com/Kobi-Ampem/ledgr/internal/ledger"
	"github.com/Kobi-Ampem/ledgr/internal/pgtest"
)

func TestMain(m *testing.M) { os.Exit(pgtest.Main(m)) }

// TestSmallRun drives a real server and checks the books afterwards.
func TestSmallRun(t *testing.T) {
	ctx := context.Background()
	pool := pgtest.NewPool(t)
	if _, err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	store := ledger.New(pool)
	srv := httptest.NewServer((&api.Server{Pool: pool, Ledger: store,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil))}).Handler())
	defer srv.Close()
	_, key, _ := auth.Create(ctx, pool, "load", false)
	res, err := run(config{URL: srv.URL, Key: key, Workers: 8, Requests: 300, Users: 10, Seed: 1})
	if err != nil {
		t.Fatal(err)
	}
	if res.Requests != 300 || res.Unexpected != 0 || res.ByStatus["201"] != 300 || res.P95ms <= 0 {
		t.Fatalf("%+v", res)
	}
	if rep, err := store.Reconcile(ctx); err != nil || !rep.OK {
		t.Fatalf("books after load: %+v %v", rep, err)
	}
}
