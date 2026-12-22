package dispatcher

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zmghistas-hue/freelance-builds/webhook-relay/internal/config"
	"github.com/zmghistas-hue/freelance-builds/webhook-relay/internal/store"
)

func setup(t *testing.T, h http.HandlerFunc, maxAttempts int) (*Dispatcher, *store.Store, context.CancelFunc) {
	t.Helper()
	sink := httptest.NewServer(h)
	t.Cleanup(sink.Close)
	st, err := store.Open(filepath.Join(t.TempDir(), "d.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	cfg := config.Config{
		Workers: 2, MaxAttempts: maxAttempts, BaseBackoff: time.Millisecond, MaxBackoff: 5 * time.Millisecond,
		PollInterval: 5 * time.Millisecond, HTTPTimeout: time.Second,
		Routes: map[string]config.Route{"shop": {Source: "shop", TargetURL: sink.URL, OutboundSecret: "out"}},
	}
	d := New(st, cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	ctx, cancel := context.WithCancel(context.Background())
	go d.Run(ctx)
	return d, st, cancel
}

func waitStatus(t *testing.T, st *store.Store, id int64, want string) store.Event {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if e, _ := st.Get(context.Background(), id); e.Status == want {
			return e
		}
		time.Sleep(5 * time.Millisecond)
	}
	e, _ := st.Get(context.Background(), id)
	t.Fatalf("event %d stuck in %q (want %q), last error %q", id, e.Status, want, e.LastError)
	return e
}

func TestRetriesUntilSuccess(t *testing.T) {
	var calls atomic.Int32
	var sig, attempt string
	d, st, cancel := setup(t, func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) < 3 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		sig, attempt = r.Header.Get("X-Relay-Signature"), r.Header.Get("X-Relay-Attempt")
	}, 5)
	defer cancel()
	e, _, _ := st.Insert(context.Background(), "shop", "1", "orders/create", []byte(`{"a":1}`), time.Now())
	d.Notify()
	got := waitStatus(t, st, e.ID, store.StatusDelivered)
	if got.Attempts != 3 || attempt != "3" || !strings.HasPrefix(sig, "t=") {
		t.Fatalf("attempts=%d header attempt=%q sig=%q", got.Attempts, attempt, sig)
	}
	if d.Stats.Retried.Load() != 2 || d.Stats.Delivered.Load() != 1 {
		t.Fatalf("stats: %s", d.Stats.String())
	}
}

func TestDeadLetterAfterMaxAttempts(t *testing.T) {
	_, st, cancel := setup(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	}, 3)
	defer cancel()
	e, _, _ := st.Insert(context.Background(), "shop", "1", "", []byte(`{}`), time.Now())
	got := waitStatus(t, st, e.ID, store.StatusDead)
	if got.Attempts != 3 {
		t.Fatalf("attempts=%d", got.Attempts)
	}
}

func TestClientErrorIsPermanent(t *testing.T) {
	var calls atomic.Int32
	_, st, cancel := setup(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusUnprocessableEntity)
	}, 5)
	defer cancel()
	e, _, _ := st.Insert(context.Background(), "shop", "1", "", []byte(`{}`), time.Now())
	waitStatus(t, st, e.ID, store.StatusDead)
	if calls.Load() != 1 {
		t.Fatalf("4xx was retried %d times", calls.Load())
	}
}

func TestBackoffGrowsAndCaps(t *testing.T) {
	base, max := 100*time.Millisecond, time.Second
	for attempt, want := range map[int]time.Duration{1: 100 * time.Millisecond, 3: 400 * time.Millisecond, 10: time.Second} {
		got := Backoff(attempt, base, max)
		if got < want*8/10 || got > want*12/10 {
			t.Errorf("attempt %d: %v not within 20%% of %v", attempt, got, want)
		}
	}
}
