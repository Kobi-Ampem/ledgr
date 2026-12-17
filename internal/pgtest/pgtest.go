// Package pgtest gives tests a real Postgres without any setup.
//
// Main starts a throwaway cluster for one test binary: initdb into a temporary folder,
// listening only on a Unix socket in that folder, removed when the tests end. If
// LEDGR_TEST_DSN is set, that server is used instead. NewDB then gives each test its own
// empty database, so tests never see each other's rows.
package pgtest

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

var (
	adminDSN string // the "postgres" database on the test server
	dbCount  atomic.Int64
)

// Main runs the package's tests against a test server and returns the exit code.
// Use it as: func TestMain(m *testing.M) { os.Exit(pgtest.Main(m)) }
func Main(m *testing.M) int {
	if dsn := os.Getenv("LEDGR_TEST_DSN"); dsn != "" {
		adminDSN = dsn
		return m.Run()
	}
	dir, err := os.MkdirTemp("", "ledgr-pg")
	if err != nil {
		fmt.Fprintln(os.Stderr, "pgtest:", err)
		return 1
	}
	defer os.RemoveAll(dir)
	stop, err := startCluster(dir)
	if err != nil {
		fmt.Fprintln(os.Stderr, "pgtest:", err)
		return 1
	}
	defer stop()
	adminDSN = fmt.Sprintf("host=%s user=postgres dbname=postgres", dir)
	return m.Run()
}

// startCluster creates and starts a cluster in dir. The settings trade durability for speed
// (fsync off): fine for tests, never for production.
func startCluster(dir string) (stop func(), err error) {
	bin, err := binDir()
	if err != nil {
		return nil, err
	}
	data := filepath.Join(dir, "data")
	run := func(name string, args ...string) error {
		out, err := exec.Command(filepath.Join(bin, name), args...).CombinedOutput()
		if err != nil {
			return fmt.Errorf("%s: %v\n%s", name, err, out)
		}
		return nil
	}
	if err := run("initdb", "-D", data, "-U", "postgres", "--auth=trust", "-E", "UTF8",
		"--no-sync", "--no-instructions"); err != nil {
		return nil, err
	}
	opts := strings.Join([]string{
		"-k " + dir,            // Unix socket in our folder
		"-c listen_addresses=", // no TCP
		"-c fsync=off",
		"-c synchronous_commit=off",
		"-c full_page_writes=off",
		"-c shared_buffers=32MB",
		"-c max_connections=200",
	}, " ")
	if err := run("pg_ctl", "-D", data, "-o", opts, "-l", filepath.Join(dir, "log"), "-w",
		"start"); err != nil {
		return nil, err
	}
	return func() { _ = run("pg_ctl", "-D", data, "-m", "immediate", "-w", "stop") }, nil
}

// binDir finds the Postgres server programs: PATH first, then the newest version under
// /usr/lib/postgresql (Debian and Ubuntu keep them off PATH).
func binDir() (string, error) {
	if p, err := exec.LookPath("initdb"); err == nil {
		return filepath.Dir(p), nil
	}
	dirs, _ := filepath.Glob("/usr/lib/postgresql/*/bin")
	sort.Slice(dirs, func(i, j int) bool { return version(dirs[i]) > version(dirs[j]) })
	for _, d := range dirs {
		if _, err := os.Stat(filepath.Join(d, "initdb")); err == nil {
			return d, nil
		}
	}
	return "", fmt.Errorf("initdb not found: install PostgreSQL or set LEDGR_TEST_DSN")
}

func version(binDir string) int {
	var v int
	fmt.Sscanf(filepath.Base(filepath.Dir(binDir)), "%d", &v)
	return v
}

// NewDB creates an empty database for this test, dropped when the test ends, and returns
// its connection string.
func NewDB(t testing.TB) string {
	t.Helper()
	if adminDSN == "" {
		t.Fatal("pgtest: call pgtest.Main from TestMain")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	admin, err := pgx.Connect(ctx, adminDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close(ctx)
	name := fmt.Sprintf("ledgr_test_%d_%d", os.Getpid(), dbCount.Add(1))
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if c, err := pgx.Connect(ctx, adminDSN); err == nil {
			_, _ = c.Exec(ctx, "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)")
			c.Close(ctx)
		}
	})
	return withDB(adminDSN, name)
}

// withDB swaps the database name in a connection string, keyword or URL form.
func withDB(dsn, name string) string {
	if u, err := url.Parse(dsn); err == nil && (u.Scheme == "postgres" || u.Scheme == "postgresql") {
		u.Path = "/" + name
		return u.String()
	}
	return dsn + " dbname=" + name // a later keyword wins
}

// NewPool is NewDB plus a connection pool closed when the test ends.
func NewPool(t testing.TB) *pgxpool.Pool {
	t.Helper()
	pool, err := pgxpool.New(context.Background(), NewDB(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool
}
