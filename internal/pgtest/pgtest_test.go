package pgtest

import (
	"context"
	"os"
	"testing"
)

func TestMain(m *testing.M) { os.Exit(Main(m)) }

func TestDatabasesAreSeparate(t *testing.T) {
	ctx := context.Background()
	a, b := NewPool(t), NewPool(t)
	if _, err := a.Exec(ctx, "CREATE TABLE t (x int)"); err != nil {
		t.Fatal(err)
	}
	var n int
	err := b.QueryRow(ctx, "SELECT count(*) FROM pg_tables WHERE tablename = 't'").Scan(&n)
	if err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("table from database a is visible in database b")
	}
}

func TestWithDB(t *testing.T) {
	cases := map[string]string{
		"host=/tmp/x user=postgres dbname=postgres": "host=/tmp/x user=postgres dbname=postgres dbname=d",
		// The user name "postgres" must not be mistaken for the database name.
		"postgres://postgres@localhost:5432/postgres?sslmode=disable": "postgres://postgres@localhost:5432/d?sslmode=disable",
	}
	for in, want := range cases {
		if got := withDB(in, "d"); got != want {
			t.Errorf("withDB(%q) = %q, want %q", in, got, want)
		}
	}
}
