package ratelimit

import (
	"container/heap"
	"fmt"
	"math"
	"math/rand/v2"
	"os"
	"slices"
	"testing"
	"time"
)

// TestRateBurstExperiment (experiment 4 in experiments/RESULTS.md) runs only with
// LEDGR_EXPERIMENTS=1. It drives the real Limiter with simulated time.
//
// Honest client (the workload is an assumption, stated in the results): a merchant backend
// sending 2 requests per second on average (Poisson). Every 5 minutes on average its network
// drops for 10 to 90 seconds; requests queue up and are all sent the moment it comes back.
// A refused request is retried after Retry-After (rounded up to whole seconds, as the API
// sends it). Measured: share refused at least once, and the extra delay that adds.
//
// Buggy client: a retry loop sending 200 requests per second for 60 seconds, ignoring
// Retry-After. Measured: how many requests reach the database.
func TestRateBurstExperiment(t *testing.T) {
	if os.Getenv("LEDGR_EXPERIMENTS") == "" {
		t.Skip("set LEDGR_EXPERIMENTS=1")
	}
	fmt.Println("| rate/s | burst | honest refused at least once | p99 extra delay | max extra delay | buggy client admitted in 60 s | first second |")
	fmt.Println("|---|---|---|---|---|---|---|")
	for _, rate := range []float64{5, 10, 20} {
		for _, burst := range []float64{10, 20, 50, 100, 200} {
			lim := Limit{Rate: rate, Burst: burst}
			refused, p99, max := honest(lim, 8*time.Hour, 11)
			total, first := buggy(lim)
			fmt.Printf("| %.0f | %.0f | %.2f%% | %v | %v | %d | %d |\n", rate, burst, 100*refused,
				p99.Round(100*time.Millisecond), max.Round(100*time.Millisecond), total, first)
		}
	}
}

type event struct {
	at   time.Time
	born time.Time // when the request was first meant to be sent
}

type queue []event

func (q queue) Len() int           { return len(q) }
func (q queue) Less(i, j int) bool { return q[i].at.Before(q[j].at) }
func (q queue) Swap(i, j int)      { q[i], q[j] = q[j], q[i] }
func (q *queue) Push(x any)        { *q = append(*q, x.(event)) }
func (q *queue) Pop() any          { o := *q; e := o[len(o)-1]; *q = o[:len(o)-1]; return e }

func honest(lim Limit, span time.Duration, seed uint64) (refusedShare float64, p99, max time.Duration) {
	r := rand.New(rand.NewPCG(seed, 3))
	t0 := time.Unix(0, 0)
	exp := func(mean float64) time.Duration { return time.Duration(r.ExpFloat64() * mean * float64(time.Second)) }
	// Network outages.
	type outage struct{ from, to time.Time }
	var outages []outage
	for at := t0.Add(exp(300)); at.Before(t0.Add(span)); at = at.Add(exp(300)) {
		d := time.Duration(10+r.IntN(81)) * time.Second
		outages = append(outages, outage{at, at.Add(d)})
		at = at.Add(d)
	}
	sendTime := func(at time.Time) time.Time {
		for _, o := range outages {
			if !at.Before(o.from) && at.Before(o.to) {
				return o.to
			}
		}
		return at
	}
	q := &queue{}
	for at := t0.Add(exp(0.5)); at.Before(t0.Add(span)); at = at.Add(exp(0.5)) {
		heap.Push(q, event{at: sendTime(at), born: at})
	}
	now := t0
	l := &Limiter{Now: func() time.Time { return now }}
	total, refusedOnce := q.Len(), 0
	seen := map[time.Time]bool{}
	var delays []time.Duration
	for q.Len() > 0 {
		e := heap.Pop(q).(event)
		now = e.at
		ok, wait := l.Allow("merchant", lim)
		if !ok {
			if !seen[e.born] {
				seen[e.born] = true
				refusedOnce++
			}
			secs := math.Ceil(wait.Seconds())
			heap.Push(q, event{at: now.Add(time.Duration(secs) * time.Second), born: e.born})
			continue
		}
		if seen[e.born] {
			delays = append(delays, now.Sub(sendTime(e.born)))
		}
	}
	if len(delays) == 0 {
		return 0, 0, 0
	}
	slices.Sort(delays)
	// p99 over all honest requests (most have no extra delay).
	all := make([]time.Duration, total)
	copy(all[total-len(delays):], delays)
	return float64(refusedOnce) / float64(total), all[int(0.99*float64(total-1))], delays[len(delays)-1]
}

func buggy(lim Limit) (total, first int) {
	now := time.Unix(0, 0)
	l := &Limiter{Now: func() time.Time { return now }}
	for i := range 200 * 60 {
		now = time.Unix(0, 0).Add(time.Duration(i) * 5 * time.Millisecond)
		if ok, _ := l.Allow("buggy", lim); ok {
			total++
			if i < 200 {
				first++
			}
		}
	}
	return total, first
}
