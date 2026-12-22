// Command loadgen benchmarks the relay end to end, in one process: it starts a
// downstream sink, a relay with a temporary database, and fires signed
// Shopify-style webhooks at it, then reports latency and throughput.
//
//	go run ./cmd/loadgen -n 5000 -c 32 -fail 0.1
package main

import (
	"bytes"
	"context"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/zmghistas-hue/freelance-builds/webhook-relay/internal/api"
	"github.com/zmghistas-hue/freelance-builds/webhook-relay/internal/config"
	"github.com/zmghistas-hue/freelance-builds/webhook-relay/internal/dispatcher"
	"github.com/zmghistas-hue/freelance-builds/webhook-relay/internal/signature"
	"github.com/zmghistas-hue/freelance-builds/webhook-relay/internal/store"
)

func main() {
	n := flag.Int("n", 5000, "webhooks to send")
	c := flag.Int("c", 32, "concurrent senders")
	workers := flag.Int("workers", 8, "relay delivery workers")
	failRate := flag.Float64("fail", 0, "fraction of sink responses that are 503 (exercises retries)")
	flag.Parse()

	const secret = "loadgen-secret"
	var received atomic.Int64
	sink := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		if rand.Float64() < *failRate {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		received.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer sink.Close()

	dir, _ := os.MkdirTemp("", "relay-loadgen")
	defer os.RemoveAll(dir)
	st, err := store.Open(filepath.Join(dir, "relay.db"))
	if err != nil {
		panic(err)
	}
	defer st.Close()

	cfg := config.Config{
		Workers: *workers, MaxAttempts: 10, BaseBackoff: 5 * time.Millisecond, MaxBackoff: 50 * time.Millisecond,
		PollInterval: 10 * time.Millisecond, HTTPTimeout: 5 * time.Second,
		Routes: map[string]config.Route{"shopify": {Source: "shopify", Scheme: "shopify", InboundSecret: secret, TargetURL: sink.URL}},
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	disp := dispatcher.New(st, cfg, log)
	ctx, cancel := context.WithCancel(context.Background())
	go disp.Run(ctx)
	relay := httptest.NewServer((&api.Server{Store: st, Dispatch: disp, Routes: cfg.Routes, Log: log}).Handler())
	defer relay.Close()

	client := &http.Client{Transport: &http.Transport{MaxIdleConnsPerHost: *c}}
	lat := make([]time.Duration, *n)
	var next atomic.Int64
	var wg sync.WaitGroup
	start := time.Now()
	for i := 0; i < *c; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				k := int(next.Add(1)) - 1
				if k >= *n {
					return
				}
				body := fmt.Appendf(nil, `{"id":%d,"total_price":"%d.00","line_items":[{"sku":"SKU-%d","qty":1}]}`, k, 10+k%90, k)
				req, _ := http.NewRequest(http.MethodPost, relay.URL+"/webhooks/shopify", bytes.NewReader(body))
				req.Header.Set("X-Shopify-Hmac-Sha256", signature.SignShopify(secret, body))
				req.Header.Set("X-Shopify-Webhook-Id", fmt.Sprintf("wh-%d", k))
				req.Header.Set("X-Shopify-Topic", "orders/create")
				t := time.Now()
				resp, err := client.Do(req)
				if err != nil {
					panic(err)
				}
				io.Copy(io.Discard, resp.Body)
				resp.Body.Close()
				if resp.StatusCode != http.StatusAccepted {
					panic(fmt.Sprintf("unexpected status %d", resp.StatusCode))
				}
				lat[k] = time.Since(t)
			}
		}()
	}
	wg.Wait()
	ingest := time.Since(start)

	for received.Load() < int64(*n) {
		time.Sleep(2 * time.Millisecond)
		if time.Since(start) > 2*time.Minute {
			fmt.Println("timeout waiting for deliveries")
			break
		}
	}
	total := time.Since(start)
	cancel()

	slices.Sort(lat)
	pct := func(p float64) time.Duration { return lat[int(float64(len(lat)-1)*p)] }
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	fmt.Printf("webhooks=%d senders=%d workers=%d sink_fail_rate=%.2f\n", *n, *c, *workers, *failRate)
	fmt.Printf("ingest:   %.0f req/s  p50=%v p95=%v p99=%v max=%v\n", float64(*n)/ingest.Seconds(),
		pct(0.50).Round(time.Microsecond), pct(0.95).Round(time.Microsecond), pct(0.99).Round(time.Microsecond), lat[len(lat)-1].Round(time.Microsecond))
	fmt.Printf("delivery: %d/%d delivered in %v (%.0f events/s end to end), retries=%d dead=%d\n",
		received.Load(), *n, total.Round(time.Millisecond), float64(received.Load())/total.Seconds(), disp.Stats.Retried.Load(), disp.Stats.Dead.Load())
	fmt.Printf("memory:   heap_alloc=%.1f MiB  sys=%.1f MiB  goroutines=%d\n", float64(ms.HeapAlloc)/(1<<20), float64(ms.Sys)/(1<<20), runtime.NumGoroutine())
}
