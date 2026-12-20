package webhook

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net"
	"net/http"
	"net/netip"
	"sync"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Dispatcher delivers pending webhook deliveries. Several dispatchers (in several ledgr
// processes) can run at once: each claims due rows with FOR UPDATE SKIP LOCKED and leases
// them, so a row is sent by one dispatcher at a time. Delivery is at least once: if a
// dispatcher dies after sending but before recording success, the lease expires and the
// event is sent again, with the same event id.
type Dispatcher struct {
	Pool *pgxpool.Pool
	Log  *slog.Logger

	Batch       int           // deliveries claimed per round
	Base        time.Duration // first retry delay before jitter
	Cap         time.Duration // longest retry delay
	MaxAttempts int           // then the delivery is marked dead
	Lease       time.Duration // a claimed row is retried after this if its result is never recorded
	Poll        time.Duration // wait when nothing is due
	Timeout     time.Duration // per HTTP request

	// AllowPrivate permits loopback and private addresses (tests and local development).
	AllowPrivate bool

	once   sync.Once
	client *http.Client
}

// Retry settings from experiment 3 (experiments/RESULTS.md): a receiver down for 24 hours
// loses nothing (the schedule spans about 34 hours), a short blip is retried within seconds,
// and a day-long outage costs about 58 attempts per event.
const (
	defaultBase        = 2 * time.Second
	defaultCap         = time.Hour
	defaultMaxAttempts = 80
)

func (d *Dispatcher) init() {
	d.once.Do(func() {
		if d.Batch == 0 {
			d.Batch = 32
		}
		if d.Base == 0 {
			d.Base = defaultBase
		}
		if d.Cap == 0 {
			d.Cap = defaultCap
		}
		if d.MaxAttempts == 0 {
			d.MaxAttempts = defaultMaxAttempts
		}
		if d.Lease == 0 {
			d.Lease = time.Minute
		}
		if d.Poll == 0 {
			d.Poll = time.Second
		}
		if d.Timeout == 0 {
			d.Timeout = 10 * time.Second
		}
		if d.Log == nil {
			d.Log = slog.New(slog.DiscardHandler)
		}
		dialer := &net.Dialer{Timeout: 5 * time.Second, Control: guard(d.AllowPrivate)}
		d.client = &http.Client{
			Timeout:   d.Timeout,
			Transport: &http.Transport{DialContext: dialer.DialContext, MaxIdleConnsPerHost: 4},
			// A redirect could lead to an address the guard would refuse; it still applies, but
			// a webhook endpoint that redirects is a misconfiguration: report it as a failure.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		}
	})
}

// guard refuses connections to loopback, private, link-local (cloud metadata) and other
// non-public addresses. It runs after DNS resolution, on the address actually dialled, so a
// hostname that resolves to an internal address is caught too (server-side request forgery).
func guard(allowPrivate bool) func(network, address string, c syscall.RawConn) error {
	return func(network, address string, c syscall.RawConn) error {
		if allowPrivate {
			return nil
		}
		ap, err := netip.ParseAddrPort(address)
		if err != nil {
			return err
		}
		ip := ap.Addr().Unmap()
		if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsUnspecified() ||
			ip.IsMulticast() || ip.IsLinkLocalMulticast() || ip.IsInterfaceLocalMulticast() {
			return fmt.Errorf("refusing to connect to non-public address %s", ip)
		}
		return nil
	}
}

// Backoff is the delay before retry number attempt (1 for the first retry): a random value
// between 0 and min(cap, base * 2^(attempt-1)) ("full jitter"), so receivers that failed
// together do not get all their retries at the same instant.
func Backoff(attempt int, base, cap time.Duration, r *rand.Rand) time.Duration {
	ceiling := cap
	// base << shift only when it cannot pass the cap, so the shift can never overflow.
	if shift := attempt - 1; shift < 63 && base <= cap>>shift {
		ceiling = base << shift
	}
	if r == nil {
		return time.Duration(rand.Int64N(int64(ceiling) + 1))
	}
	return time.Duration(r.Int64N(int64(ceiling) + 1))
}

type delivery struct {
	id       int64
	attempts int // including this one
	eventID  string
	payload  []byte
	url      string
	secret   string
}

// Run delivers until ctx is cancelled.
func (d *Dispatcher) Run(ctx context.Context) {
	d.init()
	for ctx.Err() == nil {
		n, err := d.RunOnce(ctx)
		if err != nil && ctx.Err() == nil {
			d.Log.Error("webhook dispatch", "err", err)
		}
		if n == 0 || err != nil {
			select {
			case <-ctx.Done():
			case <-time.After(d.Poll):
			}
		}
	}
}

// RunOnce claims up to Batch due deliveries, sends them concurrently and records the
// results. It returns how many it claimed.
func (d *Dispatcher) RunOnce(ctx context.Context) (int, error) {
	d.init()
	batch, err := d.claim(ctx)
	if err != nil || len(batch) == 0 {
		return 0, err
	}
	var wg sync.WaitGroup
	errs := make([]error, len(batch))
	for i, dl := range batch {
		wg.Go(func() { errs[i] = d.send(ctx, dl) })
	}
	wg.Wait()
	// Record outcomes even if ctx was cancelled meanwhile (shutdown): an unrecorded success
	// would be sent again after the lease.
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	for i, dl := range batch {
		if err := d.record(rctx, dl, errs[i]); err != nil {
			return len(batch), err
		}
	}
	return len(batch), nil
}

// claim leases due deliveries: it moves next_attempt_at forward by the lease and counts the
// attempt, in one short transaction, so no lock is held while sending.
func (d *Dispatcher) claim(ctx context.Context) ([]delivery, error) {
	rows, err := d.Pool.Query(ctx, `
		UPDATE webhook_deliveries d
		SET attempts = d.attempts + 1, next_attempt_at = now() + $2::interval
		FROM outbox o, webhook_endpoints e
		WHERE d.id IN (
			SELECT id FROM webhook_deliveries
			WHERE status = 'pending' AND next_attempt_at <= now()
			ORDER BY next_attempt_at
			LIMIT $1
			FOR UPDATE SKIP LOCKED)
		  AND o.id = d.outbox_id AND e.id = d.endpoint_id
		RETURNING d.id, d.attempts, o.event_id, o.payload::text, e.url, e.secret`,
		d.Batch, d.Lease)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (delivery, error) {
		var dl delivery
		var payload string
		err := r.Scan(&dl.id, &dl.attempts, &dl.eventID, &payload, &dl.url, &dl.secret)
		dl.payload = []byte(payload)
		return dl, err
	})
}

func (d *Dispatcher) send(ctx context.Context, dl delivery) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, dl.url, bytes.NewReader(dl.payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "ledgr-webhooks/1")
	req.Header.Set(EventIDHeader, dl.eventID)
	req.Header.Set(SignatureHeader, Sign(dl.secret, time.Now(), dl.payload))
	resp, err := d.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Errorf("endpoint answered %d", resp.StatusCode)
	}
	return nil
}

// record stores the outcome: delivered, retry later, or dead after MaxAttempts.
func (d *Dispatcher) record(ctx context.Context, dl delivery, sendErr error) error {
	if sendErr == nil {
		_, err := d.Pool.Exec(ctx, `UPDATE webhook_deliveries
			SET status = 'delivered', delivered_at = now(), last_error = '' WHERE id = $1`, dl.id)
		return err
	}
	msg := sendErr.Error()
	if len(msg) > 500 {
		msg = msg[:500]
	}
	if dl.attempts >= d.MaxAttempts {
		d.Log.Warn("webhook dead", "delivery", dl.id, "event", dl.eventID, "err", msg)
		_, err := d.Pool.Exec(ctx, `UPDATE webhook_deliveries
			SET status = 'dead', last_error = $2 WHERE id = $1`, dl.id, msg)
		return err
	}
	_, err := d.Pool.Exec(ctx, `UPDATE webhook_deliveries
		SET next_attempt_at = now() + $2::interval, last_error = $3 WHERE id = $1`,
		dl.id, Backoff(dl.attempts, d.Base, d.Cap, nil), msg)
	return err
}
