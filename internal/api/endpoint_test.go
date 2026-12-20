package api

import (
	"context"
	"strings"
	"testing"

	"github.com/Kobi-Ampem/ledgr/internal/webhook"
)

func TestRegisterAndDeleteEndpoint(t *testing.T) {
	e := newEnv(t)
	var ep webhook.Endpoint
	r := e.do("POST", "/v1/webhook-endpoints", e.key, `{"url":"https://shop.example/hooks"}`, nil, &ep)
	if r.StatusCode != 201 || !strings.HasPrefix(ep.Secret, "whsec_") || ep.ID == "" {
		t.Fatalf("%d %+v", r.StatusCode, ep)
	}
	if r := e.do("DELETE", "/v1/webhook-endpoints/"+ep.ID, e.client(false), nil, nil, nil); r.StatusCode != 404 {
		t.Fatalf("another client deleted it: %d", r.StatusCode)
	}
	if r := e.do("DELETE", "/v1/webhook-endpoints/"+ep.ID, e.key, nil, nil, nil); r.StatusCode != 204 {
		t.Fatalf("delete: %d", r.StatusCode)
	}
	if r := e.do("DELETE", "/v1/webhook-endpoints/"+ep.ID, e.key, nil, nil, nil); r.StatusCode != 404 {
		t.Fatalf("second delete: %d", r.StatusCode)
	}
	var active bool
	e.pool.QueryRow(context.Background(), "SELECT active FROM webhook_endpoints WHERE id = $1", ep.ID).Scan(&active)
	if active {
		t.Fatal("still active")
	}
}

func TestEndpointURLChecks(t *testing.T) {
	e := newEnv(t)
	for _, u := range []string{"", "shop.example/hooks", "ftp://shop.example", "https://user:pw@shop.example", "https://", "https://x/" + strings.Repeat("a", 2048)} {
		if r := e.do("POST", "/v1/webhook-endpoints", e.key, map[string]string{"url": u}, nil, nil); r.StatusCode != 422 {
			t.Errorf("%q: %d", u, r.StatusCode)
		}
	}
}
