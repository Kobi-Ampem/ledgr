package webhook

import (
	"context"
	"io"
	"math/rand/v2"
	"net/http"
	"sync"
	"testing"
	"time"
)

// dedupReceiver is what a careful merchant writes: verify, then process each event id once.
// It fails 30% of requests: half before processing (a crash), half after (the response is
// lost), which is the case that makes duplicates arrive.
type dedupReceiver struct {
	mu        sync.Mutex
	secret    string
	rng       *rand.Rand
	processed map[string]int
	requests  int
	duplicate int
}

func (rc *dedupReceiver) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	rc.mu.Lock()
	defer rc.mu.Unlock()
	rc.requests++
	if Verify(rc.secret, r.Header.Get(SignatureHeader), body, time.Now(), DefaultTolerance) != nil {
		w.WriteHeader(400)
		return
	}
	roll := rc.rng.Float64()
	if roll < 0.15 {
		w.WriteHeader(500) // failed before processing
		return
	}
	id := r.Header.Get(EventIDHeader)
	if rc.processed[id] > 0 {
		rc.duplicate++ // already done: acknowledge without doing it again
	}
	rc.processed[id]++
	if roll < 0.30 {
		w.WriteHeader(500) // processed, but the answer never reaches ledgr
		return
	}
	w.WriteHeader(204)
}

func TestFlakyReceiverGetsEverythingOnce(t *testing.T) {
	const events = 1000
	f := setup(t)
	rc := &dedupReceiver{rng: rand.New(rand.NewPCG(7, 7)), processed: map[string]int{}, secret: f.rc.secret}
	f.srv.Config.Handler = rc
	ids := f.emit(t, events)
	d := &Dispatcher{Pool: f.pool, AllowPrivate: true, Base: time.Millisecond,
		Cap: 20 * time.Millisecond, MaxAttempts: 30}
	ctx := context.Background()
	deadline := time.Now().Add(60 * time.Second)
	for f.statuses(t)["delivered"] < events && time.Now().Before(deadline) {
		if n, _ := d.RunOnce(ctx); n == 0 {
			time.Sleep(2 * time.Millisecond)
		}
	}
	s := f.statuses(t)
	if s["delivered"] != events || s["dead"] != 0 {
		t.Fatalf("statuses %v", s)
	}
	for _, id := range ids {
		if rc.processed[id] == 0 {
			t.Fatalf("event %s never processed", id)
		}
	}
	t.Logf("%d events, %d requests (%.2f per event), %d duplicates absorbed by the receiver",
		events, rc.requests, float64(rc.requests)/events, rc.duplicate)
	if rc.duplicate == 0 {
		t.Fatal("no duplicates arrived: the lost-response case was not exercised")
	}
}
