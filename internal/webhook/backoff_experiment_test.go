package webhook

import (
	"fmt"
	"math/rand/v2"
	"os"
	"slices"
	"testing"
	"time"
)

// TestBackoffExperiment simulates retry schedules (experiment 3 in experiments/RESULTS.md).
// Runs only with LEDGR_EXPERIMENTS=1. Each event is first tried at t=0, when the receiver's
// outage starts. During the outage every attempt fails; after it, each attempt succeeds with
// probability 0.7 (the receiver is still 30% flaky). The real Backoff function sets the gaps.
func TestBackoffExperiment(t *testing.T) {
	if os.Getenv("LEDGR_EXPERIMENTS") == "" {
		t.Skip("set LEDGR_EXPERIMENTS=1")
	}
	const events = 5000
	type outcome struct {
		after    []time.Duration // delivery time minus the outage's end
		during   []int           // attempts made during the outage
		dead     int
		attempts []int
	}
	sim := func(base, cap time.Duration, max int, outage time.Duration, seed uint64) outcome {
		r := rand.New(rand.NewPCG(seed, 1))
		var o outcome
		for range events {
			at := time.Duration(0)
			during := 0
			done := false
			for k := 1; k <= max; k++ {
				if at < outage {
					during++
				} else if r.Float64() < 0.7 {
					o.after = append(o.after, at-outage)
					o.attempts = append(o.attempts, k)
					done = true
					break
				}
				at += Backoff(k, base, cap, r)
			}
			if !done {
				o.dead++
			}
			o.during = append(o.during, during)
		}
		return o
	}
	pct := func(d []time.Duration, p float64) time.Duration {
		if len(d) == 0 {
			return 0
		}
		s := slices.Clone(d)
		slices.Sort(s)
		return s[int(p*float64(len(s)-1))]
	}
	mean := func(v []int) float64 {
		sum := 0
		for _, x := range v {
			sum += x
		}
		return float64(sum) / float64(len(v))
	}
	round := func(d time.Duration) time.Duration { return d.Round(time.Second) }
	const unlimited = 10_000

	fmt.Println("\nA. cap sweep (base 2 s, no attempt limit)")
	fmt.Println("| cap | outage | median delay after recovery | p95 delay after recovery | mean attempts during outage |")
	fmt.Println("|---|---|---|---|---|")
	for _, cap := range []time.Duration{5 * time.Minute, 30 * time.Minute, time.Hour, 2 * time.Hour} {
		for _, outage := range []time.Duration{time.Hour, 12 * time.Hour} {
			o := sim(2*time.Second, cap, unlimited, outage, 1)
			fmt.Printf("| %v | %v | %v | %v | %.1f |\n", cap, outage, round(pct(o.after, .5)),
				round(pct(o.after, .95)), mean(o.during))
		}
	}

	fmt.Println("\nB. base sweep (cap 30 min, no attempt limit), short trouble")
	fmt.Println("| base | outage | p50 delivered after | p95 delivered after | mean attempts during outage |")
	fmt.Println("|---|---|---|---|---|")
	for _, base := range []time.Duration{500 * time.Millisecond, 2 * time.Second, 10 * time.Second, time.Minute} {
		for _, outage := range []time.Duration{0, time.Minute} {
			o := sim(base, 30*time.Minute, unlimited, outage, 2)
			fmt.Printf("| %v | %v | %v | %v | %.1f |\n", base, outage,
				pct(o.after, .5).Round(100*time.Millisecond), pct(o.after, .95).Round(100*time.Millisecond), mean(o.during))
		}
	}

	fmt.Println("\nC. attempt limit (base 2 s): share of events dead")
	fmt.Println("| cap | max attempts | outage 6 h | outage 24 h | outage 48 h | median span of all attempts | mean attempts in a 24 h outage |")
	fmt.Println("|---|---|---|---|---|---|---|")
	for _, cap := range []time.Duration{30 * time.Minute, time.Hour} {
		for _, max := range []int{15, 40, 60, 80, 100, 120} {
			row := fmt.Sprintf("| %v | %d", cap, max)
			var during float64
			for _, outage := range []time.Duration{6 * time.Hour, 24 * time.Hour, 48 * time.Hour} {
				o := sim(2*time.Second, cap, max, outage, 3)
				row += fmt.Sprintf(" | %.1f%%", 100*float64(o.dead)/events)
				if outage == 24*time.Hour {
					during = mean(o.during)
				}
			}
			// The span of all attempts when every one fails (an outage longer than any schedule).
			r := rand.New(rand.NewPCG(4, 1))
			var spans []time.Duration
			for range events {
				var at time.Duration
				for k := 1; k < max; k++ {
					at += Backoff(k, 2*time.Second, cap, r)
				}
				spans = append(spans, at)
			}
			fmt.Printf("%s | %v | %.1f |\n", row, pct(spans, .5).Round(time.Minute), during)
		}
	}
}
