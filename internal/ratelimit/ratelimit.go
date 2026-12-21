// Package ratelimit is a token bucket per key, in memory.
//
// Each key's bucket holds up to Burst tokens and refills at Rate tokens per second; a request
// takes one token. A client can therefore send Burst requests at once, then Rate per second
// for as long as it likes. Buckets live in this process only: with several ledgr processes
// each has its own, so the real limit is per process (decision 0004 explains why no Redis).
package ratelimit

import (
	"math"
	"sync"
	"time"
)

type Limit struct {
	Rate  float64 // tokens per second
	Burst float64 // bucket size
}

type bucket struct {
	tokens float64
	last   time.Time
	limit  Limit
}

type Limiter struct {
	Now func() time.Time // injectable for tests; time.Now if nil

	mu      sync.Mutex
	buckets map[string]*bucket
	sweeps  int
}

// Allow takes a token from key's bucket. If none is left it returns false and how long until
// one will be.
func (l *Limiter) Allow(key string, lim Limit) (bool, time.Duration) {
	now := time.Now()
	if l.Now != nil {
		now = l.Now()
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.buckets == nil {
		l.buckets = map[string]*bucket{}
	}
	b := l.buckets[key]
	if b == nil || b.limit != lim { // new key, or its limit changed: start full
		b = &bucket{tokens: lim.Burst, last: now, limit: lim}
		l.buckets[key] = b
	}
	if elapsed := now.Sub(b.last).Seconds(); elapsed > 0 {
		b.tokens = math.Min(lim.Burst, b.tokens+elapsed*lim.Rate)
		b.last = now
	}
	l.sweep(now)
	if b.tokens >= 1 {
		b.tokens--
		return true, 0
	}
	// Round up: a bucket a hair under one token (floating-point refill) needs a fraction of
	// a nanosecond, which truncating would turn into a wait of 0.
	wait := time.Duration(math.Ceil((1 - b.tokens) / lim.Rate * float64(time.Second)))
	return false, wait
}

// sweep drops, every 10,000 calls, buckets that have refilled completely: a full bucket and
// a missing one behave the same, so memory stays proportional to active clients.
func (l *Limiter) sweep(now time.Time) {
	l.sweeps++
	if l.sweeps < 10_000 {
		return
	}
	l.sweeps = 0
	for k, b := range l.buckets {
		if b.tokens+now.Sub(b.last).Seconds()*b.limit.Rate >= b.limit.Burst {
			delete(l.buckets, k)
		}
	}
}

// Len is the number of buckets held, for tests.
func (l *Limiter) Len() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.buckets)
}
