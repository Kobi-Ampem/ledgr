package api

import (
	"context"
	"testing"
	"time"

	"github.com/Kobi-Ampem/ledgr/internal/auth"
	"github.com/Kobi-Ampem/ledgr/internal/ratelimit"
)

func TestRateLimit(t *testing.T) {
	e := newEnv(t)
	now := time.Unix(0, 0)
	e.server.Limiter = &ratelimit.Limiter{Now: func() time.Time { return now }}
	e.server.DefaultLimit = ratelimit.Limit{Rate: 100, Burst: 100}
	// This client has its own, lower limit: 3 at once, then one every 2 seconds.
	slow := e.client(false)
	c, _ := auth.Lookup(context.Background(), e.pool, slow)
	e.pool.Exec(context.Background(), `UPDATE clients SET rate_per_sec = 0.5, burst = 3 WHERE id = $1`, c.ID)
	for i := range 3 {
		if r := e.do("POST", "/v1/accounts", slow, `{"kind":"user"}`, nil, nil); r.StatusCode != 201 {
			t.Fatalf("request %d: %d", i+1, r.StatusCode)
		}
	}
	var p Problem
	r := e.do("POST", "/v1/accounts", slow, `{"kind":"user"}`, nil, &p)
	if r.StatusCode != 429 || r.Header.Get("Retry-After") != "2" || p.Type != problemBase+"rate-limited" {
		t.Fatalf("%d Retry-After %q %+v", r.StatusCode, r.Header.Get("Retry-After"), p)
	}
	// Another client is not affected.
	if r := e.do("POST", "/v1/accounts", e.key, `{"kind":"user"}`, nil, nil); r.StatusCode != 201 {
		t.Fatalf("other client: %d", r.StatusCode)
	}
	now = now.Add(2 * time.Second)
	if r := e.do("POST", "/v1/accounts", slow, `{"kind":"user"}`, nil, nil); r.StatusCode != 201 {
		t.Fatalf("after Retry-After: %d", r.StatusCode)
	}
}
