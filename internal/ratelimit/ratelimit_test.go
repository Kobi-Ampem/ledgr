package ratelimit

import (
	"fmt"
	"sync"
	"testing"
	"time"
)

type clock struct{ t time.Time }

func (c *clock) now() time.Time          { return c.t }
func (c *clock) advance(d time.Duration) { c.t = c.t.Add(d) }
func newLimiter() (*Limiter, *clock)     { c := &clock{t: time.Unix(0, 0)}; return &Limiter{Now: c.now}, c }

func TestBurstThenRate(t *testing.T) {
	l, c := newLimiter()
	lim := Limit{Rate: 2, Burst: 5}
	for i := range 5 {
		if ok, _ := l.Allow("a", lim); !ok {
			t.Fatalf("request %d of the burst refused", i+1)
		}
	}
	ok, wait := l.Allow("a", lim)
	if ok || wait != 500*time.Millisecond {
		t.Fatalf("sixth: %v, wait %v; want refused, 500ms", ok, wait)
	}
	c.advance(500 * time.Millisecond)
	if ok, _ := l.Allow("a", lim); !ok {
		t.Fatal("refused after refilling one token")
	}
	// Over 10 s at 2 per second, 20 more get through, however hard the client pushes.
	allowed := 0
	for range 1000 {
		c.advance(10 * time.Millisecond)
		if ok, _ := l.Allow("a", lim); ok {
			allowed++
		}
	}
	if allowed != 20 {
		t.Fatalf("%d allowed in 10 s, want 20", allowed)
	}
}

func TestKeysAreIndependent(t *testing.T) {
	l, _ := newLimiter()
	lim := Limit{Rate: 1, Burst: 1}
	l.Allow("a", lim)
	if ok, _ := l.Allow("a", lim); ok {
		t.Fatal("a not limited")
	}
	if ok, _ := l.Allow("b", lim); !ok {
		t.Fatal("b limited by a's traffic")
	}
}

func TestIdleBucketsAreDropped(t *testing.T) {
	l, c := newLimiter()
	lim := Limit{Rate: 10, Burst: 10}
	for i := range 10_000 {
		l.Allow(fmt.Sprint(i), lim)
	}
	c.advance(2 * time.Second) // every bucket is full again
	for range 10_000 {         // the next sweep comes within 10,000 calls
		l.Allow("x", lim)
	}
	if n := l.Len(); n > 1 {
		t.Fatalf("%d buckets kept", n)
	}
}

func TestConcurrentUseTakesExactlyBurst(t *testing.T) {
	l, _ := newLimiter() // the clock never moves: no refill
	lim := Limit{Rate: 1, Burst: 100}
	var mu sync.Mutex
	allowed := 0
	var wg sync.WaitGroup
	for range 50 {
		wg.Go(func() {
			for range 20 {
				if ok, _ := l.Allow("a", lim); ok {
					mu.Lock()
					allowed++
					mu.Unlock()
				}
			}
		})
	}
	wg.Wait()
	if allowed != 100 {
		t.Fatalf("%d allowed from a bucket of 100", allowed)
	}
}

// A refill that lands a hair under one token (0.999999999 after 333,333,333 ns at 3 per
// second) must still report a positive wait, or the API would send "Retry-After: 0" to a
// client that will be refused again.
func TestWaitIsNeverZero(t *testing.T) {
	l, c := newLimiter()
	lim := Limit{Rate: 3, Burst: 1}
	l.Allow("a", lim)
	c.advance(333_333_333 * time.Nanosecond)
	ok, wait := l.Allow("a", lim)
	if ok || wait <= 0 {
		t.Fatalf("ok %v, wait %v; want refused with a positive wait", ok, wait)
	}
}
