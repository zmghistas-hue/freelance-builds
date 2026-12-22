package api

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zmghistas-hue/freelance-builds/webhook-relay/internal/config"
	"github.com/zmghistas-hue/freelance-builds/webhook-relay/internal/signature"
	"github.com/zmghistas-hue/freelance-builds/webhook-relay/internal/store"
)

func newServer(t *testing.T) (*httptest.Server, *store.Store) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "a.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	s := &Server{
		Store: st, AdminToken: "admin", Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Routes: map[string]config.Route{
			"shopify": {Source: "shopify", Scheme: "shopify", InboundSecret: "shp", TargetURL: "http://unused"},
			"stripe":  {Source: "stripe", Scheme: "stripe", InboundSecret: "str", TargetURL: "http://unused"},
		},
	}
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)
	return srv, st
}

func post(t *testing.T, url string, body []byte, h map[string]string) (*http.Response, map[string]any) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, url, bytes.NewReader(body))
	for k, v := range h {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	json.NewDecoder(resp.Body).Decode(&out)
	return resp, out
}

func TestShopifyIngestAndDedupe(t *testing.T) {
	srv, st := newServer(t)
	body := []byte(`{"id":42}`)
	h := map[string]string{
		"X-Shopify-Hmac-Sha256": signature.SignShopify("shp", body),
		"X-Shopify-Webhook-Id":  "wh-42",
		"X-Shopify-Topic":       "orders/paid",
	}
	resp, out := post(t, srv.URL+"/webhooks/shopify", body, h)
	if resp.StatusCode != http.StatusAccepted || out["duplicate"] != false {
		t.Fatalf("first: %d %v", resp.StatusCode, out)
	}
	resp, out = post(t, srv.URL+"/webhooks/shopify", body, h)
	if resp.StatusCode != http.StatusAccepted || out["duplicate"] != true {
		t.Fatalf("retry: %d %v", resp.StatusCode, out)
	}
	e, _ := st.Get(t.Context(), 1)
	if e.Topic != "orders/paid" || e.ExternalID != "wh-42" {
		t.Fatalf("stored: %+v", e)
	}
}

func TestStripeUsesEventIDFromBody(t *testing.T) {
	srv, st := newServer(t)
	body := []byte(`{"id":"evt_123","type":"invoice.paid"}`)
	resp, _ := post(t, srv.URL+"/webhooks/stripe", body, map[string]string{"Stripe-Signature": signature.SignStripe("str", body, time.Now())})
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("status %d", resp.StatusCode)
	}
	e, _ := st.Get(t.Context(), 1)
	if e.ExternalID != "evt_123" || e.Topic != "invoice.paid" {
		t.Fatalf("stored: %+v", e)
	}
}

func TestRejectsBadSignatureAndUnknownSource(t *testing.T) {
	srv, st := newServer(t)
	resp, _ := post(t, srv.URL+"/webhooks/shopify", []byte(`{}`), map[string]string{"X-Shopify-Hmac-Sha256": "bm9wZQ=="})
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("bad sig: %d", resp.StatusCode)
	}
	resp, _ = post(t, srv.URL+"/webhooks/paypal", []byte(`{}`), nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown source: %d", resp.StatusCode)
	}
	if c, _ := st.Counts(t.Context()); c[store.StatusPending] != 0 {
		t.Fatal("rejected webhook was stored")
	}
}

func TestAdminAuthListAndReplay(t *testing.T) {
	srv, st := newServer(t)
	e, _, _ := st.Insert(t.Context(), "shopify", "x", "", []byte(`{"k":"v"}`), time.Now())
	st.MarkFailed(t.Context(), e.ID, "boom", time.Now(), true, time.Now())

	resp, _ := http.Get(srv.URL + "/events")
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("no token: %d", resp.StatusCode)
	}
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/events?status=dead", nil)
	req.Header.Set("Authorization", "Bearer admin")
	resp, _ = http.DefaultClient.Do(req)
	var list []store.Event
	json.NewDecoder(resp.Body).Decode(&list)
	if len(list) != 1 || list[0].LastError != "boom" {
		t.Fatalf("list: %+v", list)
	}
	resp, _ = post(t, srv.URL+"/events/1/replay", nil, map[string]string{"Authorization": "Bearer admin"})
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("replay: %d", resp.StatusCode)
	}
	if got, _ := st.Get(t.Context(), e.ID); got.Status != store.StatusPending {
		t.Fatalf("after replay: %s", got.Status)
	}
}

func TestHealthAndMetrics(t *testing.T) {
	srv, _ := newServer(t)
	resp, _ := http.Get(srv.URL + "/healthz")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("health %d", resp.StatusCode)
	}
	resp, _ = http.Get(srv.URL + "/metrics")
	b, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(b), `relay_events{status="pending"} 0`) {
		t.Fatalf("metrics:\n%s", b)
	}
}
