// Command ledgr runs the payments ledger API and its admin tasks.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"time"

	"github.com/Kobi-Ampem/ledgr/internal/api"
	"github.com/Kobi-Ampem/ledgr/internal/auth"
	"github.com/Kobi-Ampem/ledgr/internal/db"
	"github.com/Kobi-Ampem/ledgr/internal/ledger"
	"github.com/Kobi-Ampem/ledgr/internal/ratelimit"
	"github.com/Kobi-Ampem/ledgr/internal/scorer"
	"github.com/Kobi-Ampem/ledgr/internal/webhook"
)

const usage = `usage: ledgr <command> [flags]

commands:
  serve          run the HTTP API and the webhook dispatcher
  migrate        apply database migrations
  create-client  create an API client and print its key once
  reconcile      check every bookkeeping invariant; exit 1 if any fails

The database comes from -dsn or the LEDGR_DSN environment variable.
`

func main() {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	var err error
	switch os.Args[1] {
	case "serve":
		err = serve(os.Args[2:])
	case "migrate":
		err = migrate(os.Args[2:])
	case "create-client":
		err = createClient(os.Args[2:])
	case "reconcile":
		err = reconcile(os.Args[2:])
	default:
		fmt.Fprintf(os.Stderr, "ledgr: unknown command %q\n\n%s", os.Args[1], usage)
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "ledgr:", err)
		os.Exit(1)
	}
}

func dsnFlag(fs *flag.FlagSet) *string {
	return fs.String("dsn", os.Getenv("LEDGR_DSN"), "Postgres connection string")
}

func serve(args []string) error {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	dsn := dsnFlag(fs)
	addr := fs.String("addr", "127.0.0.1:8080", "listen address")
	allowPrivate := fs.Bool("allow-private-webhooks", false,
		"let webhooks reach loopback and private addresses (local development only)")
	// Defaults from experiment 4: absorbs a merchant's queue flushing after a 90 s network
	// drop, and holds a runaway retry loop to 10 requests per second.
	rate := fs.Float64("rate", 10, "default requests per second per client")
	burst := fs.Int("burst", 200, "default burst per client")
	// 16 from experiment 5: the most throughput with hot accounts, and more connections only
	// queue on row locks inside Postgres, where tail latency grows.
	poolSize := fs.Int("pool", 16, "database connections")
	scorerURL := fs.String("scorer-url", os.Getenv("LEDGR_SCORER_URL"),
		"fraud scorer endpoint, for example http://localhost:8000/v1/score (empty: allow all)")
	fs.Parse(args)
	ctx := context.Background()
	pool, err := db.Open(ctx, *dsn, int32(*poolSize))
	if err != nil {
		return err
	}
	defer pool.Close()
	if _, err := db.Migrate(ctx, pool); err != nil {
		return err
	}
	log := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	s := &api.Server{Pool: pool, Ledger: ledger.New(pool), Log: log,
		Limiter: &ratelimit.Limiter{}, DefaultLimit: ratelimit.Limit{Rate: *rate, Burst: float64(*burst)}}
	if *scorerURL != "" {
		s.Scorer = &scorer.HTTP{URL: *scorerURL}
	}
	srv := &http.Server{
		Addr:              *addr,
		Handler:           s.Handler(),
		ReadHeaderTimeout: 5 * time.Second, // slow clients cannot hold connections open
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	d := &webhook.Dispatcher{Pool: pool, Log: log, AllowPrivate: *allowPrivate}
	go d.Run(ctx)
	log.Info("listening", "addr", *addr)
	return srv.ListenAndServe()
}

func migrate(args []string) error {
	fs := flag.NewFlagSet("migrate", flag.ExitOnError)
	dsn := dsnFlag(fs)
	fs.Parse(args)
	ctx := context.Background()
	pool, err := db.Open(ctx, *dsn, 2)
	if err != nil {
		return err
	}
	defer pool.Close()
	applied, err := db.Migrate(ctx, pool)
	for _, name := range applied {
		fmt.Println("applied", name)
	}
	return err
}

func createClient(args []string) error {
	fs := flag.NewFlagSet("create-client", flag.ExitOnError)
	dsn := dsnFlag(fs)
	name := fs.String("name", "", "client name (required)")
	admin := fs.Bool("admin", false, "allow approving reviews and reconciling")
	fs.Parse(args)
	if *name == "" {
		return fmt.Errorf("create-client: -name is required")
	}
	ctx := context.Background()
	pool, err := db.Open(ctx, *dsn, 2)
	if err != nil {
		return err
	}
	defer pool.Close()
	c, key, err := auth.Create(ctx, pool, *name, *admin)
	if err != nil {
		return err
	}
	fmt.Printf("client %s (%s)\nAPI key, shown once: %s\n", c.ID, c.Name, key)
	return nil
}

func reconcile(args []string) error {
	fs := flag.NewFlagSet("reconcile", flag.ExitOnError)
	dsn := dsnFlag(fs)
	fs.Parse(args)
	ctx := context.Background()
	pool, err := db.Open(ctx, *dsn, 2)
	if err != nil {
		return err
	}
	defer pool.Close()
	rep, err := ledger.New(pool).Reconcile(ctx)
	if err != nil {
		return err
	}
	out, _ := json.MarshalIndent(rep, "", "  ")
	fmt.Println(string(out))
	if !rep.OK {
		return fmt.Errorf("reconciliation failed")
	}
	return nil
}
