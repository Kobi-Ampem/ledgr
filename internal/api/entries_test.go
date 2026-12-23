package api

import (
	"fmt"
	"testing"

	"github.com/Kobi-Ampem/ledgr/internal/ledger"
)

func TestEntriesPages(t *testing.T) {
	e := newEnv(t)
	float, alice := e.fund(e.key, 1)
	for i := range 11 {
		e.transfer(e.key, ledger.TransferRequest{Type: ledger.CashIn, PayerID: float, PayeeID: alice, AmountMinor: int64(i + 2)}, nil, nil)
	}
	// 12 entries on alice: 1, 2, ..., 12 pesewas. Pages of 5, newest first.
	var got []int64
	cursor := ""
	pages := 0
	for {
		var page ledger.EntryPage
		r := e.do("GET", fmt.Sprintf("/v1/accounts/%s/entries?limit=5&cursor=%s", alice, cursor), e.key, nil, nil, &page)
		if r.StatusCode != 200 {
			t.Fatal(r.StatusCode)
		}
		pages++
		for _, en := range page.Entries {
			got = append(got, en.AmountMinor)
		}
		if page.NextCursor == "" {
			break
		}
		cursor = page.NextCursor
		// A transfer arriving between pages must not shift or repeat anything.
		if pages == 1 {
			e.transfer(e.key, ledger.TransferRequest{Type: ledger.CashIn, PayerID: float, PayeeID: alice, AmountMinor: 99}, nil, nil)
		}
	}
	if pages != 3 || len(got) != 12 {
		t.Fatalf("%d pages, %d entries: %v", pages, len(got), got)
	}
	for i, amt := range got {
		if amt != int64(12-i) {
			t.Fatalf("entry %d is %d: %v", i, amt, got)
		}
	}
}

func TestEntriesChecks(t *testing.T) {
	e := newEnv(t)
	_, alice := e.fund(e.key, 1)
	for path, want := range map[string]int{
		"/v1/accounts/" + alice + "/entries?limit=0":    422,
		"/v1/accounts/" + alice + "/entries?limit=201":  422,
		"/v1/accounts/" + alice + "/entries?limit=x":    422,
		"/v1/accounts/" + alice + "/entries?cursor=-1":  422,
		"/v1/accounts/" + alice + "/entries?cursor=abc": 422,
		"/v1/accounts/" + alice + "/entries?cursor=1":   200, // nothing older: empty page
		"/v1/accounts/nope/entries":                     404,
	} {
		if r := e.do("GET", path, e.key, nil, nil, nil); r.StatusCode != want {
			t.Errorf("%s: %d, want %d", path, r.StatusCode, want)
		}
	}
	if r := e.do("GET", "/v1/accounts/"+alice+"/entries", e.client(false), nil, nil, nil); r.StatusCode != 404 {
		t.Errorf("another client listed alice's entries: %d", r.StatusCode)
	}
}
