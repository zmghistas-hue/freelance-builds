// Package dispatcher runs the worker pool that forwards stored events to
// their downstream targets with retries, exponential backoff and a dead-letter state.
package dispatcher

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/zmghistas-hue/freelance-builds/webhook-relay/internal/config"
	"github.com/zmghistas-hue/freelance-builds/webhook-relay/internal/signature"
	"github.com/zmghistas-hue/freelance-builds/webhook-relay/internal/store"
)

// Stats are cumulative counters exposed on /metrics.
type Stats struct {
	Delivered atomic.Int64
	Retried   atomic.Int64
	Dead      atomic.Int64
}

// Dispatcher claims due events and delivers them.
type Dispatcher struct {
	Store  *store.Store
	Routes map[string]config.Route
	Client *http.Client
	Log    *slog.Logger

	Workers      int
	MaxAttempts  int
	BaseBackoff  time.Duration
	MaxBackoff   time.Duration
	PollInterval time.Duration
	Now          func() time.Time

	Stats Stats
	wake  chan struct{}
}

// New builds a Dispatcher from config.
func New(st *store.Store, c config.Config, log *slog.Logger) *Dispatcher {
	return &Dispatcher{
		Store:        st,
		Routes:       c.Routes,
		Client:       &http.Client{Timeout: c.HTTPTimeout},
		Log:          log,
		Workers:      c.Workers,
		MaxAttempts:  c.MaxAttempts,
		BaseBackoff:  c.BaseBackoff,
		MaxBackoff:   c.MaxBackoff,
		PollInterval: c.PollInterval,
		Now:          time.Now,
		wake:         make(chan struct{}, 1),
	}
}

// Notify tells the workers that a new event is waiting, so they do not have
// to wait for the next poll tick. It never blocks.
func (d *Dispatcher) Notify() {
	select {
	case d.wake <- struct{}{}:
	default:
	}
}

// Run starts the worker pool and blocks until ctx is cancelled and in-flight
// deliveries have finished.
func (d *Dispatcher) Run(ctx context.Context) {
	jobs := make(chan store.Event)
	var wg sync.WaitGroup
	for i := 0; i < d.Workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for e := range jobs {
				d.deliver(context.WithoutCancel(ctx), e)
			}
		}()
	}

	ticker := time.NewTicker(d.PollInterval)
	defer ticker.Stop()
	for {
		// Drain everything that is due before sleeping again.
		for ctx.Err() == nil {
			batch, err := d.Store.ClaimDue(ctx, d.Workers*4, d.Now())
			if err != nil {
				if ctx.Err() == nil {
					d.Log.Error("claim", "err", err)
				}
				break
			}
			for _, e := range batch {
				jobs <- e
			}
			if len(batch) == 0 {
				break
			}
		}
		select {
		case <-ctx.Done():
			close(jobs)
			wg.Wait()
			return
		case <-ticker.C:
		case <-d.wake:
		}
	}
}

func (d *Dispatcher) deliver(ctx context.Context, e store.Event) {
	now := d.Now()
	route, ok := d.Routes[e.Source]
	if !ok {
		d.fail(ctx, e, "no route for source "+e.Source, true)
		return
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, route.TargetURL, bytes.NewReader(e.Payload))
	if err != nil {
		d.fail(ctx, e, err.Error(), true)
		return
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Relay-Event-Id", strconv.FormatInt(e.ID, 10))
	req.Header.Set("X-Relay-Source", e.Source)
	req.Header.Set("X-Relay-Topic", e.Topic)
	req.Header.Set("X-Relay-Attempt", strconv.Itoa(e.Attempts+1))
	req.Header.Set("Idempotency-Key", e.Source+":"+e.ExternalID)
	if route.OutboundSecret != "" {
		req.Header.Set("X-Relay-Signature", signature.Sign(route.OutboundSecret, e.Payload, now))
	}

	resp, err := d.Client.Do(req)
	if err != nil {
		d.fail(ctx, e, err.Error(), false)
		return
	}
	io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	resp.Body.Close()

	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		if err := d.Store.MarkDelivered(ctx, e.ID, d.Now()); err != nil {
			d.Log.Error("mark delivered", "id", e.ID, "err", err)
			return
		}
		d.Stats.Delivered.Add(1)
		d.Log.Debug("delivered", "id", e.ID, "source", e.Source, "attempt", e.Attempts+1)
	case resp.StatusCode == http.StatusRequestTimeout || resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500:
		d.fail(ctx, e, "target returned "+resp.Status, false)
	default:
		// Other 4xx answers mean the target rejected the payload; retrying won't help.
		d.fail(ctx, e, "target rejected: "+resp.Status, true)
	}
}

func (d *Dispatcher) fail(ctx context.Context, e store.Event, reason string, permanent bool) {
	attempt := e.Attempts + 1
	dead := permanent || attempt >= d.MaxAttempts
	next := d.Now().Add(Backoff(attempt, d.BaseBackoff, d.MaxBackoff))
	if err := d.Store.MarkFailed(ctx, e.ID, reason, next, dead, d.Now()); err != nil {
		d.Log.Error("mark failed", "id", e.ID, "err", err)
		return
	}
	if dead {
		d.Stats.Dead.Add(1)
		d.Log.Warn("dead-lettered", "id", e.ID, "source", e.Source, "attempts", attempt, "reason", reason)
		return
	}
	d.Stats.Retried.Add(1)
	d.Log.Info("retry scheduled", "id", e.ID, "attempt", attempt, "next", next.Format(time.RFC3339), "reason", reason)
}

// Backoff returns base*2^(attempt-1), capped at max, with ±20% jitter so many
// failing events don't all retry in the same instant.
func Backoff(attempt int, base, max time.Duration) time.Duration {
	if attempt < 1 {
		attempt = 1
	}
	d := base
	for i := 1; i < attempt && d < max; i++ {
		d *= 2
	}
	if d > max {
		d = max
	}
	jitter := time.Duration(float64(d) * (rand.Float64()*0.4 - 0.2))
	return d + jitter
}

// String makes the stats readable in logs.
func (s *Stats) String() string {
	return fmt.Sprintf("delivered=%d retried=%d dead=%d", s.Delivered.Load(), s.Retried.Load(), s.Dead.Load())
}
