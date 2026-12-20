package webhook

import (
	"context"
	"io"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Kobi-Ampem/ledgr/internal/db"
	"github.com/Kobi-Ampem/ledgr/internal/outbox"
	"github.com/Kobi-Ampem/ledgr/internal/pgtest"
)

func TestMain(m *testing.M) { os.Exit(pgtest.Main(m)) }

// receiver records deliveries; fail decides per request whether to answer 500.
type receiver struct {
	mu     sync.Mutex
	secret string
	got    map[string]int // event id -> requests
	bad    int            // requests whose signature did not verify
	fail   func() bool
}

func (rc *receiver) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	rc.mu.Lock()
	defer rc.mu.Unlock()
	if Verify(rc.secret, r.Header.Get(SignatureHeader), body, time.Now(), DefaultTolerance) != nil {
		rc.bad++
		w.WriteHeader(400)
		return
	}
	if rc.fail != nil && rc.fail() {
		w.WriteHeader(500)
		return
	}
	rc.got[r.Header.Get(EventIDHeader)]++
}

type fixture struct {
	pool   *pgxpool.Pool
	client string
	rc     *receiver
	srv    *httptest.Server
}

func setup(t *testing.T) *fixture {
	ctx := context.Background()
	pool := pgtest.NewPool(t)
	if _, err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	f := &fixture{pool: pool, rc: &receiver{got: map[string]int{}}}
	pool.QueryRow(ctx, `INSERT INTO clients (name, key_hash) VALUES ('c', 'h') RETURNING id`).Scan(&f.client)
	f.srv = httptest.NewServer(f.rc)
	t.Cleanup(f.srv.Close)
	ep, err := CreateEndpoint(ctx, pool, f.client, f.srv.URL+"/hooks")
	if err != nil {
		t.Fatal(err)
	}
	f.rc.secret = ep.Secret
	return f
}

// emit writes n events.
func (f *fixture) emit(t *testing.T, n int) []string {
	ctx := context.Background()
	var ids []string
	for i := range n {
		pgx.BeginFunc(ctx, f.pool, func(tx pgx.Tx) error {
			e, err := outbox.Emit(ctx, tx, f.client, "transfer.posted", map[string]int{"n": i})
			ids = append(ids, e.ID)
			return err
		})
	}
	return ids
}

func (f *fixture) statuses(t *testing.T) map[string]int {
	rows, _ := f.pool.Query(context.Background(), `SELECT status, count(*) FROM webhook_deliveries GROUP BY status`)
	out := map[string]int{}
	for rows.Next() {
		var s string
		var n int
		rows.Scan(&s, &n)
		out[s] = n
	}
	return out
}

func TestDeliversSignedEvents(t *testing.T) {
	f := setup(t)
	ids := f.emit(t, 3)
	d := &Dispatcher{Pool: f.pool, AllowPrivate: true}
	if n, err := d.RunOnce(context.Background()); n != 3 || err != nil {
		t.Fatalf("%d %v", n, err)
	}
	for _, id := range ids {
		if f.rc.got[id] != 1 {
			t.Errorf("event %s received %d times", id, f.rc.got[id])
		}
	}
	if f.rc.bad != 0 || f.statuses(t)["delivered"] != 3 {
		t.Fatalf("bad signatures %d, statuses %v", f.rc.bad, f.statuses(t))
	}
	if n, _ := d.RunOnce(context.Background()); n != 0 {
		t.Fatalf("delivered events claimed again: %d", n)
	}
}

func TestFailureRetriesThenDies(t *testing.T) {
	f := setup(t)
	f.rc.fail = func() bool { return true }
	f.emit(t, 1)
	d := &Dispatcher{Pool: f.pool, AllowPrivate: true, Base: time.Millisecond, Cap: 5 * time.Millisecond, MaxAttempts: 4}
	ctx := context.Background()
	d.RunOnce(ctx)
	var attempts int
	var lastErr string
	var due bool
	f.pool.QueryRow(ctx, `SELECT attempts, last_error, next_attempt_at > now() - interval '1 second'
		FROM webhook_deliveries`).Scan(&attempts, &lastErr, &due)
	if attempts != 1 || !strings.Contains(lastErr, "500") {
		t.Fatalf("after one failure: attempts %d, last error %q", attempts, lastErr)
	}
	for range 50 {
		d.RunOnce(ctx)
		time.Sleep(5 * time.Millisecond)
	}
	f.pool.QueryRow(ctx, `SELECT attempts FROM webhook_deliveries`).Scan(&attempts)
	if s := f.statuses(t); s["dead"] != 1 || attempts != 4 {
		t.Fatalf("statuses %v, attempts %d; want dead after 4", s, attempts)
	}
}

func TestDispatchersDoNotShareRows(t *testing.T) {
	f := setup(t)
	f.emit(t, 200)
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			d := &Dispatcher{Pool: f.pool, AllowPrivate: true, Batch: 10}
			for {
				if n, err := d.RunOnce(context.Background()); n == 0 || err != nil {
					return
				}
			}
		})
	}
	wg.Wait()
	if len(f.rc.got) != 200 {
		t.Fatalf("%d events received", len(f.rc.got))
	}
	for id, n := range f.rc.got {
		if n != 1 {
			t.Fatalf("event %s sent %d times by competing dispatchers", id, n)
		}
	}
}

func TestPrivateAddressesRefused(t *testing.T) {
	f := setup(t)
	f.emit(t, 1)
	d := &Dispatcher{Pool: f.pool, MaxAttempts: 1} // AllowPrivate false; the receiver is on 127.0.0.1
	d.RunOnce(context.Background())
	var lastErr string
	f.pool.QueryRow(context.Background(), `SELECT last_error FROM webhook_deliveries`).Scan(&lastErr)
	if len(f.rc.got) != 0 || !strings.Contains(lastErr, "non-public address 127.0.0.1") {
		t.Fatalf("received %d, last error %q", len(f.rc.got), lastErr)
	}
}

func TestBackoff(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 1))
	base, cap := time.Second, time.Minute
	for attempt := 1; attempt <= 200; attempt++ {
		ceiling := cap // the doubling passes a minute after 7 attempts
		if attempt <= 6 {
			ceiling = base << (attempt - 1)
		}
		for range 100 {
			if b := Backoff(attempt, base, cap, r); b < 0 || b > ceiling {
				t.Fatalf("attempt %d: %v outside [0, %v]", attempt, b, ceiling)
			}
		}
	}
}
