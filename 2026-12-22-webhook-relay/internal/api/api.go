// Package api exposes the HTTP surface: webhook intake, admin endpoints,
// health and metrics.
package api

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/zmghistas-hue/freelance-builds/webhook-relay/internal/config"
	"github.com/zmghistas-hue/freelance-builds/webhook-relay/internal/dispatcher"
	"github.com/zmghistas-hue/freelance-builds/webhook-relay/internal/signature"
	"github.com/zmghistas-hue/freelance-builds/webhook-relay/internal/store"
)

// MaxBody caps the size of an accepted webhook.
const MaxBody = 1 << 20

// Server holds the handlers' dependencies.
type Server struct {
	Store      *store.Store
	Dispatch   *dispatcher.Dispatcher
	Routes     map[string]config.Route
	AdminToken string
	Log        *slog.Logger
	Now        func() time.Time
	started    time.Time
}

// Handler returns the router.
func (s *Server) Handler() http.Handler {
	if s.Now == nil {
		s.Now = time.Now
	}
	s.started = s.Now()
	mux := http.NewServeMux()
	mux.HandleFunc("POST /webhooks/{source}", s.ingest)
	mux.HandleFunc("GET /healthz", s.health)
	mux.HandleFunc("GET /metrics", s.metrics)
	mux.HandleFunc("GET /events", s.admin(s.listEvents))
	mux.HandleFunc("GET /events/{id}", s.admin(s.getEvent))
	mux.HandleFunc("POST /events/{id}/replay", s.admin(s.replay))
	return mux
}

func (s *Server) ingest(w http.ResponseWriter, r *http.Request) {
	source := strings.ToLower(r.PathValue("source"))
	route, ok := s.Routes[source]
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "unknown source"})
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, MaxBody))
	if err != nil {
		writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "body too large or unreadable"})
		return
	}
	if err := signature.Verify(route.Scheme, route.InboundSecret, r.Header, body, s.Now()); err != nil {
		s.Log.Warn("rejected webhook", "source", source, "err", err)
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid signature"})
		return
	}
	extID, topic := identify(route.Scheme, r.Header, body)
	e, dup, err := s.Store.Insert(r.Context(), source, extID, topic, body, s.Now())
	if err != nil {
		s.Log.Error("store insert", "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not store event"})
		return
	}
	if !dup && s.Dispatch != nil {
		s.Dispatch.Notify()
	}
	// 202: the event is durable and will be delivered asynchronously. Providers
	// only need a fast 2xx; the slow downstream call never blocks them.
	writeJSON(w, http.StatusAccepted, map[string]any{"id": e.ID, "duplicate": dup, "status": e.Status})
}

// identify picks the provider's own event id (for dedupe) and topic.
func identify(scheme string, h http.Header, body []byte) (extID, topic string) {
	switch scheme {
	case "shopify":
		extID = firstNonEmpty(h.Get("X-Shopify-Webhook-Id"), h.Get("X-Shopify-Event-Id"))
		topic = h.Get("X-Shopify-Topic")
	case "stripe":
		var ev struct {
			ID   string `json:"id"`
			Type string `json:"type"`
		}
		if json.Unmarshal(body, &ev) == nil {
			extID, topic = ev.ID, ev.Type
		}
	default:
		extID = firstNonEmpty(h.Get("X-Event-Id"), h.Get("Idempotency-Key"))
		topic = h.Get("X-Event-Type")
	}
	if extID == "" {
		sum := sha256.Sum256(body)
		extID = "sha256:" + hex.EncodeToString(sum[:])
	}
	return extID, topic
}

func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	if _, err := s.Store.Counts(r.Context()); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "db unavailable"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "uptime_s": int(s.Now().Sub(s.started).Seconds())})
}

// metrics writes Prometheus text format without pulling in the client library.
func (s *Server) metrics(w http.ResponseWriter, r *http.Request) {
	counts, err := s.Store.Counts(r.Context())
	if err != nil {
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "text/plain; version=0.0.4")
	fmt.Fprintln(w, "# HELP relay_events Events currently stored, by status.")
	fmt.Fprintln(w, "# TYPE relay_events gauge")
	for _, st := range []string{store.StatusPending, store.StatusDelivering, store.StatusDelivered, store.StatusDead} {
		fmt.Fprintf(w, "relay_events{status=%q} %d\n", st, counts[st])
	}
	if d := s.Dispatch; d != nil {
		fmt.Fprintln(w, "# TYPE relay_deliveries_total counter")
		fmt.Fprintf(w, "relay_deliveries_total %d\n", d.Stats.Delivered.Load())
		fmt.Fprintln(w, "# TYPE relay_retries_total counter")
		fmt.Fprintf(w, "relay_retries_total %d\n", d.Stats.Retried.Load())
		fmt.Fprintln(w, "# TYPE relay_dead_letters_total counter")
		fmt.Fprintf(w, "relay_dead_letters_total %d\n", d.Stats.Dead.Load())
	}
}

func (s *Server) admin(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.AdminToken == "" {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "admin API disabled: set RELAY_ADMIN_TOKEN"})
			return
		}
		got := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if subtle.ConstantTimeCompare([]byte(got), []byte(s.AdminToken)) != 1 {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
			return
		}
		next(w, r)
	}
}

func (s *Server) listEvents(w http.ResponseWriter, r *http.Request) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit <= 0 || limit > 500 {
		limit = 50
	}
	events, err := s.Store.List(r.Context(), r.URL.Query().Get("status"), limit)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, events)
}

func (s *Server) getEvent(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad id"})
		return
	}
	e, err := s.Store.Get(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
		return
	} else if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"event": e, "payload": json.RawMessage(validJSON(e.Payload))})
}

func (s *Server) replay(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad id"})
		return
	}
	if err := s.Store.Requeue(r.Context(), id, s.Now()); err != nil {
		writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
		return
	}
	if s.Dispatch != nil {
		s.Dispatch.Notify()
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"id": id, "status": store.StatusPending})
}

func validJSON(b []byte) []byte {
	if json.Valid(b) {
		return b
	}
	q, _ := json.Marshal(string(b))
	return q
}

func firstNonEmpty(v ...string) string {
	for _, s := range v {
		if s != "" {
			return s
		}
	}
	return ""
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}
