package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Kobi-Ampem/ledgr/internal/auth"
	"github.com/Kobi-Ampem/ledgr/internal/db"
	"github.com/Kobi-Ampem/ledgr/internal/ledger"
	"github.com/Kobi-Ampem/ledgr/internal/pgtest"
)

func TestMain(m *testing.M) { os.Exit(pgtest.Main(m)) }

type env struct {
	t      testing.TB
	server *Server
	srv    *httptest.Server
	pool   *pgxpool.Pool
	key    string // a normal client's key
}

func newEnv(t testing.TB) *env {
	t.Helper()
	ctx := context.Background()
	pool := pgtest.NewPool(t)
	if _, err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	s := &Server{Pool: pool, Ledger: ledger.New(pool),
		Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)
	e := &env{t: t, server: s, srv: srv, pool: pool}
	e.key = e.client(false)
	return e
}

// client creates an API client and returns its key.
func (e *env) client(admin bool) string {
	_, key, err := auth.Create(context.Background(), e.pool, "test", admin)
	if err != nil {
		e.t.Fatal(err)
	}
	return key
}

// do sends a request with key (none if empty) and decodes a JSON response into out.
func (e *env) do(method, path, key string, body any, hdr map[string]string, out any) *http.Response {
	e.t.Helper()
	var rd io.Reader
	switch b := body.(type) {
	case nil:
	case string:
		rd = bytes.NewBufferString(b)
	default:
		j, _ := json.Marshal(b)
		rd = bytes.NewReader(j)
	}
	req, _ := http.NewRequest(method, e.srv.URL+path, rd)
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	if out != nil {
		if err := json.Unmarshal(data, out); err != nil {
			e.t.Fatalf("%s %s: %d %s: %v", method, path, resp.StatusCode, data, err)
		}
	}
	return resp
}

func (e *env) open(key string, kind ledger.Kind) string {
	e.t.Helper()
	var a ledger.Account
	if r := e.do("POST", "/v1/accounts", key, map[string]any{"kind": kind}, nil, &a); r.StatusCode != 201 {
		e.t.Fatalf("open account: %d", r.StatusCode)
	}
	return a.ID
}

func TestHealthz(t *testing.T) {
	e := newEnv(t)
	if r := e.do("GET", "/healthz", "", nil, nil, nil); r.StatusCode != 200 {
		t.Fatal(r.StatusCode)
	}
}

func TestAuthRequired(t *testing.T) {
	e := newEnv(t)
	var p Problem
	r := e.do("POST", "/v1/accounts", "", `{"kind":"user"}`, nil, &p)
	if r.StatusCode != 401 || r.Header.Get("WWW-Authenticate") == "" || p.Status != 401 {
		t.Fatalf("no key: %d %+v", r.StatusCode, p)
	}
	if r.Header.Get("Content-Type") != "application/problem+json" {
		t.Fatalf("content type %q", r.Header.Get("Content-Type"))
	}
	if r := e.do("POST", "/v1/accounts", "lk_nope", `{"kind":"user"}`, nil, nil); r.StatusCode != 401 {
		t.Fatalf("bad key: %d", r.StatusCode)
	}
}

func TestOpenAndReadAccount(t *testing.T) {
	e := newEnv(t)
	var a ledger.Account
	r := e.do("POST", "/v1/accounts", e.key, `{"kind":"merchant","label":"Ama's shop"}`, nil, &a)
	if r.StatusCode != 201 || r.Header.Get("Location") != "/v1/accounts/"+a.ID {
		t.Fatalf("%d %q", r.StatusCode, r.Header.Get("Location"))
	}
	if a.Kind != ledger.Merchant || a.Label != "Ama's shop" || a.Currency != "GHS" ||
		a.MinBalanceMinor == nil || *a.MinBalanceMinor != 0 {
		t.Fatalf("%+v", a)
	}
	var got ledger.Account
	if r := e.do("GET", "/v1/accounts/"+a.ID, e.key, nil, nil, &got); r.StatusCode != 200 || got.ID != a.ID {
		t.Fatalf("%d %+v", r.StatusCode, got)
	}
	// Another client cannot see it, and the answer is the same as for no account at all.
	other := e.client(false)
	for _, id := range []string{a.ID, "00000000-0000-0000-0000-000000000000", "nope"} {
		if r := e.do("GET", "/v1/accounts/"+id, other, nil, nil, nil); r.StatusCode != 404 {
			t.Errorf("GET %s by another client: %d", id, r.StatusCode)
		}
	}
}

func TestBadBodies(t *testing.T) {
	e := newEnv(t)
	cases := map[string]int{
		`{"kind":"user","extra":1}`:    400, // unknown field
		`{"kind":"user"} {"kind":"x"}`: 400, // trailing data
		`{"kind":`:                     400,
		`{"kind":"bank"}`:              422,
	}
	for body, want := range cases {
		var p Problem
		if r := e.do("POST", "/v1/accounts", e.key, body, nil, &p); r.StatusCode != want {
			t.Errorf("%s: %d, want %d (%+v)", body, r.StatusCode, want, p)
		}
	}
}
