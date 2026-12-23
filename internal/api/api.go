// Package api is ledgr's HTTP interface.
package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Kobi-Ampem/ledgr/internal/auth"
	"github.com/Kobi-Ampem/ledgr/internal/idem"
	"github.com/Kobi-Ampem/ledgr/internal/ledger"
	"github.com/Kobi-Ampem/ledgr/internal/ratelimit"
	"github.com/Kobi-Ampem/ledgr/internal/scorer"
	"github.com/Kobi-Ampem/ledgr/internal/webhook"
)

// maxBody caps request bodies; every valid request is far smaller.
const maxBody = 64 << 10

type Server struct {
	Pool   *pgxpool.Pool
	Ledger *ledger.Store
	Log    *slog.Logger

	// Limiter, if set, limits each client's requests; DefaultLimit applies unless the client
	// has its own.
	Limiter      *ratelimit.Limiter
	DefaultLimit ratelimit.Limit

	// Scorer decides whether a transfer posts, waits for review or is rejected. Nil allows all.
	Scorer scorer.Scorer
}

type route struct {
	pattern string // method and path, as http.ServeMux reads them
	handler http.Handler
}

// routes is every endpoint; docs/openapi.yaml must list exactly these (TestSpecMatchesRoutes).
func (s *Server) routes() []route {
	return []route{
		{"GET /healthz", http.HandlerFunc(s.healthz)},
		{"POST /v1/accounts", s.authed(s.openAccount)},
		{"GET /v1/accounts/{id}", s.authed(s.getAccount)},
		{"GET /v1/accounts/{id}/entries", s.authed(s.listEntries)},
		{"POST /v1/transfers", s.authed(s.createTransfer)},
		{"GET /v1/transfers/{id}", s.authed(s.getTransfer)},
		{"POST /v1/transfers/{id}/approve", s.authed(s.admin(s.approve))},
		{"POST /v1/transfers/{id}/reject", s.authed(s.admin(s.reject))},
		{"GET /v1/admin/reconcile", s.authed(s.admin(s.reconcile))},
		{"POST /v1/webhook-endpoints", s.authed(s.createEndpoint)},
		{"DELETE /v1/webhook-endpoints/{id}", s.authed(s.deleteEndpoint)},
	}
}

// Handler returns the routes, wrapped in panic recovery and request logging.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	for _, rt := range s.routes() {
		mux.Handle(rt.pattern, rt.handler)
	}
	return s.logged(mux)
}

type ctxKey struct{}

func clientFrom(ctx context.Context) auth.Client { return ctx.Value(ctxKey{}).(auth.Client) }

// authed requires "Authorization: Bearer <key>" and puts the client in the context.
func (s *Server) authed(h http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok {
			w.Header().Set("WWW-Authenticate", `Bearer realm="ledgr"`)
			writeProblem(w, http.StatusUnauthorized, "unauthorized", "Missing API key", "")
			return
		}
		c, err := auth.Lookup(r.Context(), s.Pool, key)
		if errors.Is(err, auth.ErrUnknownKey) {
			w.Header().Set("WWW-Authenticate", `Bearer realm="ledgr", error="invalid_token"`)
			writeProblem(w, http.StatusUnauthorized, "unauthorized", "Unknown API key", "")
			return
		}
		if err != nil {
			s.internal(w, r, err)
			return
		}
		if s.Limiter != nil {
			if ok, wait := s.Limiter.Allow(c.ID, s.limitFor(c)); !ok {
				// Whole seconds, rounded up, so a client that waits exactly this long gets in.
				secs := max(1, int(math.Ceil(wait.Seconds())))
				w.Header().Set("Retry-After", strconv.Itoa(secs))
				writeProblem(w, http.StatusTooManyRequests, "rate-limited", "Too many requests",
					"slow down and retry after the Retry-After header's seconds")
				return
			}
		}
		h(w, r.WithContext(context.WithValue(r.Context(), ctxKey{}, c)))
	})
}

func (s *Server) limitFor(c auth.Client) ratelimit.Limit {
	lim := s.DefaultLimit
	if c.RatePerSec != nil {
		lim.Rate = *c.RatePerSec
	}
	if c.Burst != nil {
		lim.Burst = float64(*c.Burst)
	}
	return lim
}

type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(code int) {
	w.status = code
	w.ResponseWriter.WriteHeader(code)
}

// logged logs one line per request and turns a panic into a 500.
func (s *Server) logged(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		sw := &statusWriter{ResponseWriter: w, status: http.StatusOK}
		defer func() {
			if p := recover(); p != nil {
				s.internal(sw, r, fmt.Errorf("panic: %v", p))
			}
			s.Log.Info("request", "method", r.Method, "path", r.URL.Path, "status", sw.status,
				"ms", time.Since(start).Milliseconds())
		}()
		h.ServeHTTP(sw, r)
	})
}

// internal logs the real error and tells the client nothing about it.
func (s *Server) internal(w http.ResponseWriter, r *http.Request, err error) {
	s.Log.Error("internal error", "method", r.Method, "path", r.URL.Path, "err", err)
	writeProblem(w, http.StatusInternalServerError, "internal", "Internal error", "")
}

// decode reads one JSON object into v, rejecting unknown fields and trailing data.
func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody))
	dec.DisallowUnknownFields()
	err := dec.Decode(v)
	if err == nil && dec.Decode(&struct{}{}) != io.EOF {
		err = errors.New("unexpected data after the JSON object")
	}
	if err != nil {
		writeProblem(w, http.StatusBadRequest, "bad-json", "Malformed request body", err.Error())
		return false
	}
	return true
}

// refusal maps a ledger refusal to a problem; ok is false for anything else.
func refusal(err error) (p Problem, ok bool) {
	var inv *ledger.InvalidError
	switch {
	case errors.As(err, &inv):
		return newProblem(http.StatusUnprocessableEntity, "invalid", "Request not allowed", inv.Reason), true
	case errors.Is(err, ledger.ErrNotFound):
		return newProblem(http.StatusNotFound, "not-found", "Not found", ""), true
	case errors.Is(err, ledger.ErrInsufficientFunds):
		return newProblem(http.StatusUnprocessableEntity, "insufficient-funds", "Insufficient funds",
			"the payer's balance would go below its floor"), true
	}
	return Problem{}, false
}

// ledgerError sends a refusal as a problem, and anything else as an internal error.
func (s *Server) ledgerError(w http.ResponseWriter, r *http.Request, err error) {
	if p, ok := refusal(err); ok {
		sendProblem(w, p)
		return
	}
	s.internal(w, r, err)
}

func (s *Server) healthz(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	if err := s.Pool.Ping(ctx); err != nil {
		writeProblem(w, http.StatusServiceUnavailable, "unavailable", "Database unreachable", "")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) openAccount(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Kind  ledger.Kind `json:"kind"`
		Label string      `json:"label"`
	}
	if !decode(w, r, &req) {
		return
	}
	a, err := s.Ledger.OpenAccount(r.Context(), clientFrom(r.Context()).ID, req.Kind, req.Label)
	if err != nil {
		s.ledgerError(w, r, err)
		return
	}
	w.Header().Set("Location", "/v1/accounts/"+a.ID)
	writeJSON(w, http.StatusCreated, a)
}

func (s *Server) getAccount(w http.ResponseWriter, r *http.Request) {
	a, err := s.Ledger.Account(r.Context(), clientFrom(r.Context()).ID, r.PathValue("id"))
	if err != nil {
		s.ledgerError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, a)
}

// createTransfer posts a transfer once per Idempotency-Key. The key, the transfer and the
// stored response commit in one database transaction. Refusals (insufficient funds, wrong
// account kinds) are stored and replayed too; failures (5xx) are not, so they can be retried.
func (s *Server) createTransfer(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	c := clientFrom(ctx)
	key := r.Header.Get("Idempotency-Key")
	if key == "" || len(key) > 255 {
		writeProblem(w, http.StatusBadRequest, "idempotency-key-required",
			"Idempotency-Key header required", "send a unique key of 1 to 255 characters per transfer")
		return
	}
	var req ledger.TransferRequest
	if !decode(w, r, &req) {
		return
	}
	if err := req.Validate(); err != nil {
		s.ledgerError(w, r, err) // nothing happened, so nothing is stored for the key
		return
	}
	canonical, _ := json.Marshal(req) // field order and spacing do not change the hash
	hash := idem.Hash(canonical)
	if s.replay(w, r, c.ID, key, hash) {
		return
	}
	// Score before taking any lock: the scorer may take up to its timeout (decision 0004).
	id := ledger.NewID()
	d, scored, err := s.score(ctx, c.ID, id, req)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	var (
		claimed bool
		status  int
		body    []byte
		txnID   *string
	)
	err = pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		var err error
		if claimed, err = idem.Claim(ctx, tx, c.ID, key, hash); err != nil || !claimed {
			return err
		}
		t, err := ledger.CreateTx(ctx, tx, c.ID, id, req, verdictStatus[d.Decision])
		switch p, refused := refusal(err); {
		case err == nil:
			if scored {
				if err := ledger.SaveScoreTx(ctx, tx, t.ID, d.Score, string(d.Decision),
					d.Threshold, d.ModelVersion, d.Reasons); err != nil {
					return err
				}
			}
			status, txnID = http.StatusCreated, &t.ID
			body, _ = json.Marshal(t)
		case refused:
			status = p.Status
			body, _ = json.Marshal(p)
		default:
			return err
		}
		return idem.Save(ctx, tx, c.ID, key, status, body, txnID)
	})
	if err != nil {
		s.internal(w, r, err)
		return
	}
	if !claimed { // a concurrent request with this key committed first
		if !s.replay(w, r, c.ID, key, hash) {
			s.internal(w, r, errors.New("idempotency key claimed but not found"))
		}
		return
	}
	send(w, status, body, txnID, false)
}

var verdictStatus = map[scorer.Verdict]ledger.Status{
	scorer.Allow:  ledger.Posted,
	scorer.Review: ledger.PendingReview,
	scorer.Block:  ledger.Rejected,
}

// score builds the transaction.created event from unlocked balances and asks the scorer.
// If an account does not exist, nothing is scored (scored is false) and posting refuses it.
func (s *Server) score(ctx context.Context, clientID, id string, req ledger.TransferRequest) (scorer.Decision, bool, error) {
	allow := scorer.Decision{TxnID: id, Decision: scorer.Allow}
	if s.Scorer == nil {
		return allow, false, nil
	}
	payer, payee, err := s.Ledger.Snapshot(ctx, clientID, req)
	if ledger.IsRefusal(err) {
		return allow, false, nil
	}
	if err != nil {
		return allow, false, err
	}
	e := scorer.Event{
		EventID: ledger.NewID(), TxnID: id, CreatedAt: time.Now().UTC(), Type: string(req.Type),
		AmountMinor: req.AmountMinor, Currency: "GHS",
		Payer: scorer.Party{AccountID: payer.ID, BalanceBeforeMinor: payer.BalanceMinor,
			BalanceAfterMinor: payer.BalanceMinor - req.AmountMinor},
		Payee: scorer.Party{AccountID: payee.ID, BalanceBeforeMinor: payee.BalanceMinor,
			BalanceAfterMinor: payee.BalanceMinor + req.AmountMinor},
	}
	return scorer.Decide(ctx, s.Scorer, e), true, nil
}

// admin lets only operator clients through.
func (s *Server) admin(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !clientFrom(r.Context()).IsAdmin {
			writeProblem(w, http.StatusForbidden, "forbidden", "Operators only", "")
			return
		}
		h(w, r)
	}
}

func (s *Server) approve(w http.ResponseWriter, r *http.Request) {
	s.decided(w, r, s.Ledger.Approve)
}

func (s *Server) reject(w http.ResponseWriter, r *http.Request) {
	s.decided(w, r, s.Ledger.Reject)
}

func (s *Server) decided(w http.ResponseWriter, r *http.Request,
	f func(context.Context, string) (ledger.Transaction, error)) {
	t, err := f(r.Context(), r.PathValue("id"))
	if errors.Is(err, ledger.ErrNotPending) {
		writeProblem(w, http.StatusConflict, "not-pending", "Already decided",
			"only a transfer pending review can be approved or rejected")
		return
	}
	if err != nil {
		s.ledgerError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, t)
}

// replay sends the stored response for key, if there is one. A stored key with a different
// request is refused: the client is reusing a key for a new transfer.
func (s *Server) replay(w http.ResponseWriter, r *http.Request, clientID, key string, hash []byte) bool {
	stored, err := idem.Get(r.Context(), s.Pool, clientID, key)
	if err != nil {
		s.internal(w, r, err)
		return true
	}
	if stored == nil {
		return false
	}
	if !bytes.Equal(stored.RequestHash, hash) {
		writeProblem(w, http.StatusUnprocessableEntity, "idempotency-key-reused",
			"Idempotency-Key reused", "this key was already used with a different request")
		return true
	}
	send(w, stored.StatusCode, stored.Body, stored.TransactionID, true)
	return true
}

// send writes a stored or fresh transfer response.
func send(w http.ResponseWriter, status int, body []byte, txnID *string, replayed bool) {
	if status >= 400 {
		w.Header().Set("Content-Type", "application/problem+json")
	} else {
		w.Header().Set("Content-Type", "application/json")
	}
	if txnID != nil {
		w.Header().Set("Location", "/v1/transfers/"+*txnID)
	}
	if replayed {
		w.Header().Set("Idempotent-Replayed", "true")
	}
	w.WriteHeader(status)
	w.Write(append(body, '\n'))
}

func (s *Server) getTransfer(w http.ResponseWriter, r *http.Request) {
	t, err := s.Ledger.Transaction(r.Context(), clientFrom(r.Context()).ID, r.PathValue("id"))
	if err != nil {
		s.ledgerError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, t)
}

func (s *Server) createEndpoint(w http.ResponseWriter, r *http.Request) {
	var req struct {
		URL string `json:"url"`
	}
	if !decode(w, r, &req) {
		return
	}
	e, err := webhook.CreateEndpoint(r.Context(), s.Pool, clientFrom(r.Context()).ID, req.URL)
	var bad *webhook.InvalidURLError
	if errors.As(err, &bad) {
		writeProblem(w, http.StatusUnprocessableEntity, "invalid", "Request not allowed", bad.Reason)
		return
	}
	if err != nil {
		s.internal(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, e)
}

func (s *Server) deleteEndpoint(w http.ResponseWriter, r *http.Request) {
	err := webhook.DeactivateEndpoint(r.Context(), s.Pool, clientFrom(r.Context()).ID, r.PathValue("id"))
	if errors.Is(err, webhook.ErrNotFound) {
		writeProblem(w, http.StatusNotFound, "not-found", "Not found", "")
		return
	}
	if err != nil {
		s.internal(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) listEntries(w http.ResponseWriter, r *http.Request) {
	limit := 50
	if v := r.URL.Query().Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil {
			writeProblem(w, http.StatusUnprocessableEntity, "invalid", "Request not allowed", "limit must be a number")
			return
		}
		limit = n
	}
	page, err := s.Ledger.Entries(r.Context(), clientFrom(r.Context()).ID, r.PathValue("id"),
		r.URL.Query().Get("cursor"), limit)
	if err != nil {
		s.ledgerError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, page)
}

// reconcile answers 200 when the books are right and 500 with the same report when not, so
// a plain HTTP monitor can alert on it.
func (s *Server) reconcile(w http.ResponseWriter, r *http.Request) {
	rep, err := s.Ledger.Reconcile(r.Context())
	if err != nil {
		s.internal(w, r, err)
		return
	}
	status := http.StatusOK
	if !rep.OK {
		status = http.StatusInternalServerError
		s.Log.Error("reconciliation failed", "report", rep)
	}
	writeJSON(w, status, rep)
}
