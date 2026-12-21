// Package scorer asks a fraud model whether to allow a transfer, using the interface agreed
// with the momo-fraud-detection project (docs/INTERFACE.md): POST /v1/score with a
// transaction.created event, answered with a score and a decision.
//
// The rule that matters: if the scorer is slow, down or answers nonsense, the transfer goes
// to review. A failure never becomes "allow".
package scorer

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"
)

// Timeout is the longest ledgr waits for a score (agreed in the interface).
const Timeout = 200 * time.Millisecond

type Party struct {
	AccountID          string `json:"account_id"`
	BalanceBeforeMinor int64  `json:"balance_before_minor"`
	BalanceAfterMinor  int64  `json:"balance_after_minor"`
}

// Event is transaction.created. Its type and balance fields mirror PaySim's columns, so the
// model needs no translation.
type Event struct {
	EventID     string    `json:"event_id"`
	TxnID       string    `json:"txn_id"`
	CreatedAt   time.Time `json:"created_at"`
	Type        string    `json:"type"`
	AmountMinor int64     `json:"amount_minor"`
	Currency    string    `json:"currency"`
	Payer       Party     `json:"payer"`
	Payee       Party     `json:"payee"`
}

type Verdict string

const (
	Allow  Verdict = "allow"
	Review Verdict = "review"
	Block  Verdict = "block"
)

type Decision struct {
	TxnID        string   `json:"txn_id"`
	Score        float64  `json:"score"`
	Decision     Verdict  `json:"decision"`
	Threshold    float64  `json:"threshold"`
	ModelVersion string   `json:"model_version"`
	Reasons      []string `json:"reasons"`
}

type Scorer interface {
	Score(ctx context.Context, e Event) (Decision, error)
}

// AllowAll is the stand-in until the fraud service exists.
type AllowAll struct{}

func (AllowAll) Score(_ context.Context, e Event) (Decision, error) {
	return Decision{TxnID: e.TxnID, Decision: Allow, ModelVersion: "allow-all"}, nil
}

// HTTP calls a scorer service.
type HTTP struct {
	URL    string // for example http://scorer:8000/v1/score
	Client *http.Client
}

func (h *HTTP) Score(ctx context.Context, e Event) (Decision, error) {
	body, err := json.Marshal(e)
	if err != nil {
		return Decision{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, h.URL, bytes.NewReader(body))
	if err != nil {
		return Decision{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	client := h.Client
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return Decision{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return Decision{}, fmt.Errorf("scorer answered %d", resp.StatusCode)
	}
	var d Decision
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&d); err != nil {
		return Decision{}, fmt.Errorf("scorer answer: %w", err)
	}
	switch {
	case d.TxnID != e.TxnID:
		return Decision{}, fmt.Errorf("scorer answered for transaction %q, not %q", d.TxnID, e.TxnID)
	case d.Decision != Allow && d.Decision != Review && d.Decision != Block:
		return Decision{}, fmt.Errorf("scorer decision %q", d.Decision)
	case d.Score < 0 || d.Score > 1:
		return Decision{}, fmt.Errorf("scorer score %v outside [0, 1]", d.Score)
	}
	return d, nil
}

// Decide scores e within Timeout. Any failure becomes a review, with the reason recorded.
func Decide(ctx context.Context, s Scorer, e Event) Decision {
	ctx, cancel := context.WithTimeout(ctx, Timeout)
	defer cancel()
	d, err := s.Score(ctx, e)
	if err != nil {
		return Decision{TxnID: e.TxnID, Decision: Review, ModelVersion: "unavailable",
			Reasons: []string{"scorer unavailable: " + err.Error()}}
	}
	return d
}
