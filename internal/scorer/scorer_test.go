package scorer

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

var event = Event{EventID: "e1", TxnID: "t1", Type: "TRANSFER", AmountMinor: 500, Currency: "GHS"}

// fake answers with body after delay, or with status if it is not 200.
func fake(t *testing.T, delay time.Duration, status int, body string) *HTTP {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var e Event
		if err := json.NewDecoder(r.Body).Decode(&e); err != nil || e.TxnID != "t1" {
			t.Errorf("scorer got %+v, %v", e, err)
		}
		select {
		case <-time.After(delay):
		case <-r.Context().Done():
			return
		}
		w.WriteHeader(status)
		w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return &HTTP{URL: srv.URL + "/v1/score"}
}

func TestDecisionsPassThrough(t *testing.T) {
	for _, v := range []Verdict{Allow, Review, Block} {
		s := fake(t, 0, 200, `{"txn_id":"t1","score":0.42,"decision":"`+string(v)+`","threshold":0.3,"model_version":"m7","reasons":["amount","balance drained","new payee"]}`)
		d := Decide(context.Background(), s, event)
		if d.Decision != v || d.Score != 0.42 || d.ModelVersion != "m7" || len(d.Reasons) != 3 {
			t.Errorf("%s: %+v", v, d)
		}
	}
}

func TestFailuresBecomeReview(t *testing.T) {
	cases := map[string]*HTTP{
		"slow":          fake(t, 300*time.Millisecond, 200, `{"txn_id":"t1","decision":"allow"}`),
		"error status":  fake(t, 0, 500, `{"txn_id":"t1","decision":"allow"}`),
		"not JSON":      fake(t, 0, 200, `allow`),
		"other txn":     fake(t, 0, 200, `{"txn_id":"t2","decision":"allow"}`),
		"unknown":       fake(t, 0, 200, `{"txn_id":"t1","decision":"maybe"}`),
		"score above 1": fake(t, 0, 200, `{"txn_id":"t1","score":7,"decision":"allow"}`),
		"unreachable":   {URL: "http://127.0.0.1:1/v1/score"},
	}
	for name, s := range cases {
		start := time.Now()
		d := Decide(context.Background(), s, event)
		if d.Decision != Review || len(d.Reasons) != 1 || !strings.HasPrefix(d.Reasons[0], "scorer unavailable") {
			t.Errorf("%s: %+v", name, d)
		}
		if took := time.Since(start); took > Timeout+100*time.Millisecond {
			t.Errorf("%s: took %v, more than the timeout", name, took)
		}
	}
}

func TestAllowAll(t *testing.T) {
	if d := Decide(context.Background(), AllowAll{}, event); d.Decision != Allow || d.TxnID != "t1" {
		t.Fatalf("%+v", d)
	}
}
