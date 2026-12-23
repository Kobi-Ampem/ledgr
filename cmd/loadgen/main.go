// Command loadgen sends transfers to a running ledgr and reports throughput, latency
// percentiles and the count of each response status.
//
//	loadgen -url http://127.0.0.1:8080 -key lk_... -workers 50 -requests 20000
//
// It opens its own accounts (a system float and -users user accounts, funded by cash-ins),
// then sends transfers between random users, each with a fresh Idempotency-Key. Run ledgr
// with a rate limit above the load (-rate, -burst), or the limit is what gets measured.
package main

import (
	"bytes"
	crand "crypto/rand"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"os"
	"slices"
	"sync"
	"time"
)

type config struct {
	URL      string
	Key      string
	Workers  int
	Requests int
	Users    int
	Seed     uint64
}

type Result struct {
	Requests   int            `json:"requests"`
	Seconds    float64        `json:"seconds"`
	PerSecond  float64        `json:"per_second"`
	P50ms      float64        `json:"p50_ms"`
	P95ms      float64        `json:"p95_ms"`
	P99ms      float64        `json:"p99_ms"`
	MaxMs      float64        `json:"max_ms"`
	ByStatus   map[string]int `json:"by_status"`
	Unexpected int            `json:"unexpected"` // anything but 201 or 422 (insufficient funds)
}

func main() {
	var c config
	flag.StringVar(&c.URL, "url", "http://127.0.0.1:8080", "ledgr base URL")
	flag.StringVar(&c.Key, "key", os.Getenv("LEDGR_KEY"), "API key")
	flag.IntVar(&c.Workers, "workers", 50, "concurrent clients")
	flag.IntVar(&c.Requests, "requests", 10_000, "transfers to send")
	flag.IntVar(&c.Users, "users", 1_000, "user accounts to spread transfers over")
	flag.Uint64Var(&c.Seed, "seed", 1, "random seed")
	asJSON := flag.Bool("json", false, "print the result as JSON")
	flag.Parse()
	res, err := run(c)
	if err != nil {
		fmt.Fprintln(os.Stderr, "loadgen:", err)
		os.Exit(1)
	}
	if *asJSON {
		json.NewEncoder(os.Stdout).Encode(res)
		return
	}
	fmt.Printf("%d transfers in %.1f s: %.0f/s; latency p50 %.1f ms, p95 %.1f ms, p99 %.1f ms, max %.1f ms\n",
		res.Requests, res.Seconds, res.PerSecond, res.P50ms, res.P95ms, res.P99ms, res.MaxMs)
	fmt.Println("statuses:", res.ByStatus)
}

type client struct {
	cfg  config
	http *http.Client
}

func (c *client) post(path string, body any, out any) (int, error) {
	b, _ := json.Marshal(body)
	req, _ := http.NewRequest(http.MethodPost, c.cfg.URL+path, bytes.NewReader(b))
	req.Header.Set("Authorization", "Bearer "+c.cfg.Key)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", crand.Text())
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	if out != nil && resp.StatusCode < 300 {
		if err := json.Unmarshal(data, out); err != nil {
			return resp.StatusCode, err
		}
	}
	return resp.StatusCode, nil
}

func run(cfg config) (Result, error) {
	c := &client{cfg: cfg, http: &http.Client{
		Timeout:   30 * time.Second,
		Transport: &http.Transport{MaxIdleConnsPerHost: cfg.Workers},
	}}
	// Setup: a float and funded users.
	var acct struct{ ID string }
	if code, err := c.post("/v1/accounts", map[string]string{"kind": "system"}, &acct); err != nil || code != 201 {
		return Result{}, fmt.Errorf("open float: %d %v", code, err)
	}
	float := acct.ID
	users := make([]string, cfg.Users)
	for i := range users {
		if code, err := c.post("/v1/accounts", map[string]string{"kind": "user"}, &acct); err != nil || code != 201 {
			return Result{}, fmt.Errorf("open user: %d %v", code, err)
		}
		users[i] = acct.ID
		if code, err := c.post("/v1/transfers", map[string]any{"type": "CASH_IN", "payer_id": float,
			"payee_id": users[i], "amount_minor": 1_000_000}, nil); err != nil || code != 201 {
			return Result{}, fmt.Errorf("fund user: %d %v", code, err)
		}
	}

	jobs := make(chan [2]string, cfg.Requests)
	rng := rand.New(rand.NewPCG(cfg.Seed, 9))
	for range cfg.Requests {
		a, b := rng.IntN(len(users)), rng.IntN(len(users)-1)
		if b >= a {
			b++
		}
		jobs <- [2]string{users[a], users[b]}
	}
	close(jobs)

	var mu sync.Mutex
	lat := make([]time.Duration, 0, cfg.Requests)
	res := Result{ByStatus: map[string]int{}}
	var wg sync.WaitGroup
	start := time.Now()
	for range cfg.Workers {
		wg.Go(func() {
			for j := range jobs {
				t0 := time.Now()
				code, err := c.post("/v1/transfers", map[string]any{"type": "TRANSFER",
					"payer_id": j[0], "payee_id": j[1], "amount_minor": 1 + rand.IntN(5_000)}, nil)
				d := time.Since(t0)
				mu.Lock()
				lat = append(lat, d)
				key := fmt.Sprint(code)
				if err != nil {
					key = "error"
				}
				res.ByStatus[key]++
				if code != 201 && code != 422 {
					res.Unexpected++
				}
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	elapsed := time.Since(start)
	slices.Sort(lat)
	ms := func(p float64) float64 {
		return float64(lat[int(p*float64(len(lat)-1))].Microseconds()) / 1000
	}
	res.Requests = len(lat)
	res.Seconds = elapsed.Seconds()
	res.PerSecond = float64(len(lat)) / elapsed.Seconds()
	res.P50ms, res.P95ms, res.P99ms, res.MaxMs = ms(.5), ms(.95), ms(.99), ms(1)
	return res, nil
}
