package db

import (
	"context"
	"os"
	"sync"
	"testing"
	"testing/fstest"

	"github.com/Kobi-Ampem/ledgr/internal/pgtest"
)

func TestMain(m *testing.M) { os.Exit(pgtest.Main(m)) }

func TestMigrateAppliesInOrderOnce(t *testing.T) {
	ctx := context.Background()
	pool := pgtest.NewPool(t)
	fsys := fstest.MapFS{
		"0002_b.sql": {Data: []byte("INSERT INTO a VALUES (2);")},
		"0001_a.sql": {Data: []byte("CREATE TABLE a (x int); INSERT INTO a VALUES (1);")},
		"notes.md":   {Data: []byte("ignored")},
	}
	applied, err := migrate(ctx, pool, fsys)
	if err != nil {
		t.Fatal(err)
	}
	if len(applied) != 2 || applied[0] != "0001_a.sql" {
		t.Fatalf("applied %v", applied)
	}
	applied, err = migrate(ctx, pool, fsys)
	if err != nil || len(applied) != 0 {
		t.Fatalf("second run applied %v, err %v", applied, err)
	}
	var n int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM a").Scan(&n); err != nil || n != 2 {
		t.Fatalf("rows %d, err %v", n, err)
	}
}

func TestFailedMigrationLeavesNothing(t *testing.T) {
	ctx := context.Background()
	pool := pgtest.NewPool(t)
	fsys := fstest.MapFS{"0001_bad.sql": {Data: []byte("CREATE TABLE a (x int); SELECT nope;")}}
	if _, err := migrate(ctx, pool, fsys); err == nil {
		t.Fatal("expected an error")
	}
	var exists bool
	pool.QueryRow(ctx, "SELECT to_regclass('a') IS NOT NULL").Scan(&exists)
	if exists {
		t.Fatal("half-applied migration left table a behind")
	}
}

func TestConcurrentMigratorsApplyOnce(t *testing.T) {
	ctx := context.Background()
	pool := pgtest.NewPool(t)
	fsys := fstest.MapFS{"0001_a.sql": {Data: []byte("CREATE TABLE a (x int);")}}
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for range 8 {
		wg.Go(func() {
			if _, err := migrate(ctx, pool, fsys); err != nil {
				errs <- err
			}
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
}

func TestEmbeddedMigrations(t *testing.T) {
	ctx := context.Background()
	pool := pgtest.NewPool(t)
	if _, err := Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
}
