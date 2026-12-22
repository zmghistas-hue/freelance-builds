# Webhook Relay

A small Go service that sits between webhook providers (Shopify, Stripe, or any
HMAC-signed source) and your own backend. It verifies each webhook, stores it
durably, answers the provider in milliseconds, and then forwards the event to
your service with retries, exponential backoff and a dead-letter queue.

## Problem

A very common freelance request: *"sync Shopify orders / Stripe payments into
our ERP, CRM or warehouse system, and don't lose events."* Pointing the provider
straight at your backend breaks in predictable ways:

- the provider times out (Shopify gives you about 5 s) while your backend is slow;
- your backend is down for a deploy and events are dropped after the provider gives up;
- providers retry, so the same order arrives twice;
- unsigned endpoints accept forged requests.

This relay solves all four with one binary and one SQLite file.

## Features

- **Signature verification**: Shopify (`X-Shopify-Hmac-Sha256`), Stripe
  (`Stripe-Signature`, with a 5-minute replay window) and a generic
  `X-Signature: sha256=<hex>` scheme. Constant-time comparisons.
- **Durable outbox**: an event is written to SQLite (WAL mode) *before* the
  `202 Accepted` is returned, so a crash never loses an acknowledged webhook.
- **Idempotent intake**: deduplicated on `(source, provider event id)`, so provider
  retries are harmless. Falls back to a SHA-256 of the body when there is no id.
- **Reliable delivery**: worker pool, exponential backoff with ±20% jitter,
  `5xx`/`408`/`429`/network errors retried, other `4xx` dead-lettered at once.
  Leases recover events from a worker that died mid-delivery.
- **Signed forwarding**: each forwarded request carries `X-Relay-Signature`
  (`t=<unix>,v1=<hmac>`), `Idempotency-Key`, `X-Relay-Event-Id`, `X-Relay-Topic`
  and `X-Relay-Attempt`.
- **Admin API**: list events, inspect one, replay dead letters (bearer token).
- **Ops**: `/healthz`, Prometheus `/metrics`, JSON logs, graceful shutdown.
- **One dependency**: the pure-Go SQLite driver. No cgo, static binary.

## Architecture

```
 Shopify / Stripe / any source
            │  POST /webhooks/{source}
            ▼
 ┌──────────────────────────── relay ────────────────────────────┐
 │  api.ingest                                                    │
 │   1. read body (1 MiB cap)                                     │
 │   2. verify HMAC for the route's scheme ──✗──► 401             │
 │   3. INSERT … ON CONFLICT DO NOTHING  (dedupe)                 │
 │   4. 202 Accepted  +  Notify()                                 │
 │              │                                                 │
 │              ▼                                                 │
 │   ┌──────── SQLite (WAL) events table ────────┐                │
 │   │ pending → delivering → delivered          │                │
 │   │      ▲         │                          │                │
 │   │      └─retry───┤ (backoff)                │                │
 │   │                └──────────► dead ─replay─►│ pending        │
 │   └───────────────────────────────────────────┘                │
 │              │ ClaimDue (UPDATE … RETURNING, lease)            │
 │              ▼                                                 │
 │   dispatcher: N workers ──POST + X-Relay-Signature──┐          │
 └─────────────────────────────────────────────────────┼──────────┘
                                                       ▼
                                          your ERP / CRM / backend
```

| Package | Role |
|---|---|
| `internal/config` | Reads env vars, one route per source |
| `internal/signature` | Verifies inbound HMACs, signs outbound requests |
| `internal/store` | SQLite outbox: insert/dedupe, claim with lease, retry, dead-letter, replay |
| `internal/dispatcher` | Worker pool, backoff, retry classification, counters |
| `internal/api` | HTTP routes (Go 1.22+ pattern router), admin auth, metrics |
| `cmd/relay` | Wires it together, graceful shutdown |
| `cmd/loadgen` | In-process end-to-end benchmark |

### Design choices

- **SQLite over Redis/Kafka**: one file, no extra server, and transactions give
  exactly the outbox semantics needed. One writer connection avoids
  `SQLITE_BUSY`; measured intake is about 6,600 webhooks/s on 4 cores, far
  above typical store traffic. Swap the `store` package for Postgres
  (`FOR UPDATE SKIP LOCKED`) if you need several relay instances.
- **Polling plus a wake-up channel**: new events are delivered immediately via
  `Notify()`; the poll tick only picks up retries whose backoff has elapsed.
- **At-least-once delivery**: if the target answers 2xx but the relay crashes
  before recording it, the event is sent again after the lease ends. The
  `Idempotency-Key` header lets the target ignore the repeat.

## Stack

- Go 1.26+ (the SQLite driver needs it; built and tested with Go 1.27), standard library `net/http`, `log/slog`
- [`modernc.org/sqlite`](https://pkg.go.dev/modernc.org/sqlite) v1.64.0 (pure Go)

## Run

```bash
cp .env.example .env            # fill in secrets and targets
set -a && . ./.env && set +a
go run ./cmd/relay
```

Or build a static binary:

```bash
CGO_ENABLED=0 go build -o relay ./cmd/relay && ./relay
```

Point Shopify at `https://your-host/webhooks/shopify` and Stripe at
`https://your-host/webhooks/stripe`.

### Verify the forwarded request in your backend

```text
X-Relay-Signature: t=1798700000,v1=<hex HMAC-SHA256(OUT_SECRET, "t.body")>
```

Recompute the HMAC over `"<t>.<raw body>"`, compare in constant time, and
reject timestamps older than a few minutes.

## API

| Method | Path | Auth | Purpose |
|---|---|---|---|
| POST | `/webhooks/{source}` | provider signature | Intake |
| GET | `/events?status=dead&limit=50` | `Bearer $RELAY_ADMIN_TOKEN` | List events |
| GET | `/events/{id}` | admin | One event with its payload |
| POST | `/events/{id}/replay` | admin | Requeue a dead or delivered event |
| GET | `/healthz` | none | Liveness plus DB check |
| GET | `/metrics` | none | Prometheus counters and gauges |

The admin API is disabled until `RELAY_ADMIN_TOKEN` is set.

## Sample output

A signed Shopify webhook sent twice (provider retry), then a forged one, with a
target that fails the first delivery:

```text
$ curl -X POST localhost:8088/webhooks/shopify -H "X-Shopify-Hmac-Sha256: $SIG" \
    -H "X-Shopify-Webhook-Id: b54557e4-…" -H "X-Shopify-Topic: orders/create" -d "$BODY"
{"duplicate":false,"id":1,"status":"pending"}
{"duplicate":true,"id":1,"status":"pending"}       # same webhook again
{"error":"invalid signature"}                       # forged signature

$ curl -H "Authorization: Bearer $RELAY_ADMIN_TOKEN" localhost:8088/events
[{"id":1,"source":"shopify","external_id":"b54557e4-…","topic":"orders/create",
  "status":"delivered","attempts":2, …}]

$ curl localhost:8088/metrics
relay_events{status="delivered"} 1
relay_deliveries_total 1
relay_retries_total 1
relay_dead_letters_total 0
```

Logs:

```json
{"level":"INFO","msg":"listening","addr":"127.0.0.1:8088","routes":["shopify"],"workers":4}
{"level":"INFO","msg":"retry scheduled","id":1,"attempt":1,"reason":"target returned 503 Service Unavailable"}
{"level":"WARN","msg":"rejected webhook","source":"shopify","err":"invalid signature"}
{"level":"INFO","msg":"stopped","stats":"delivered=1 retried=1 dead=0"}
```

## Tests and benchmark

```bash
go test ./...            # unit + HTTP tests, about 0.4 s
go test -race ./...      # race detector, clean
go run ./cmd/loadgen -n 5000 -c 32            # healthy target
go run ./cmd/loadgen -n 5000 -c 32 -fail 0.2  # target fails 20% of calls
```

Results on a 4-core Linux VM:

```text
ingest:   6670 req/s  p50=3.9ms p95=11.6ms p99=16.7ms
delivery: 5000/5000 delivered in 960ms (5208 events/s end to end), retries=0
with 20% target failures: 5000/5000 delivered in 1.25s, retries=1284, dead=0
```

## Limits and next steps

- Single instance (single SQLite writer). For horizontal scaling move the
  store to Postgres with `SKIP LOCKED`.
- No retention job yet: delivered rows stay until you prune them
  (`DELETE FROM events WHERE status='delivered' AND updated_at < …`).
- Per-route fan-out to several targets would be a small change in `config` and
  `dispatcher`.
