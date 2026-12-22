// Package store is the durable outbox: every accepted webhook is written here
// before it is acknowledged, and workers claim due events from it.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	_ "modernc.org/sqlite" // pure-Go SQLite driver, no cgo
)

// Event statuses.
const (
	StatusPending    = "pending"
	StatusDelivering = "delivering"
	StatusDelivered  = "delivered"
	StatusDead       = "dead"
)

// Event is one received webhook and its delivery state.
type Event struct {
	ID          int64     `json:"id"`
	Source      string    `json:"source"`
	ExternalID  string    `json:"external_id"`
	Topic       string    `json:"topic"`
	Payload     []byte    `json:"-"`
	Status      string    `json:"status"`
	Attempts    int       `json:"attempts"`
	NextAttempt time.Time `json:"next_attempt_at"`
	LastError   string    `json:"last_error,omitempty"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// Store wraps a SQLite database.
type Store struct {
	db    *sql.DB
	Lease time.Duration // how long a claimed event stays invisible to other workers
}

const schema = `
CREATE TABLE IF NOT EXISTS events (
  id           INTEGER PRIMARY KEY AUTOINCREMENT,
  source       TEXT    NOT NULL,
  external_id  TEXT    NOT NULL,
  topic        TEXT    NOT NULL DEFAULT '',
  payload      BLOB    NOT NULL,
  status       TEXT    NOT NULL,
  attempts     INTEGER NOT NULL DEFAULT 0,
  next_attempt INTEGER NOT NULL,
  lease_until  INTEGER NOT NULL DEFAULT 0,
  last_error   TEXT    NOT NULL DEFAULT '',
  created_at   INTEGER NOT NULL,
  updated_at   INTEGER NOT NULL,
  UNIQUE (source, external_id)
);
CREATE INDEX IF NOT EXISTS events_due ON events (status, next_attempt);
`

// Open opens (or creates) the database at path. Use ":memory:" in tests.
func Open(path string) (*Store, error) {
	dsn := "file:" + path + "?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=synchronous(NORMAL)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	// SQLite allows one writer at a time; a single connection removes
	// SQLITE_BUSY errors and keeps :memory: databases shared.
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrate: %w", err)
	}
	return &Store{db: db, Lease: 30 * time.Second}, nil
}

// Close closes the database.
func (s *Store) Close() error { return s.db.Close() }

// Insert stores a new event. If (source, externalID) already exists it returns
// the existing event and duplicate=true, which makes provider retries harmless.
func (s *Store) Insert(ctx context.Context, source, externalID, topic string, payload []byte, now time.Time) (e Event, duplicate bool, err error) {
	ms := now.UnixMilli()
	res, err := s.db.ExecContext(ctx, `
		INSERT INTO events (source, external_id, topic, payload, status, next_attempt, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (source, external_id) DO NOTHING`,
		source, externalID, topic, payload, StatusPending, ms, ms, ms)
	if err != nil {
		return e, false, err
	}
	n, _ := res.RowsAffected()
	row := s.db.QueryRowContext(ctx, selectCols+` WHERE source = ? AND external_id = ?`, source, externalID)
	e, err = scan(row)
	return e, n == 0, err
}

// ClaimDue atomically leases up to limit events that are due for delivery:
// pending events whose next attempt has come, and delivering events whose
// lease ran out (a worker crashed mid-delivery).
func (s *Store) ClaimDue(ctx context.Context, limit int, now time.Time) ([]Event, error) {
	ms := now.UnixMilli()
	rows, err := s.db.QueryContext(ctx, `
		UPDATE events SET status = ?, lease_until = ?, updated_at = ?
		WHERE id IN (
		  SELECT id FROM events
		  WHERE (status = ? AND next_attempt <= ?) OR (status = ? AND lease_until <= ?)
		  ORDER BY next_attempt, id LIMIT ?)
		RETURNING `+cols,
		StatusDelivering, now.Add(s.Lease).UnixMilli(), ms,
		StatusPending, ms, StatusDelivering, ms, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Event
	for rows.Next() {
		e, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// MarkDelivered records a successful delivery.
func (s *Store) MarkDelivered(ctx context.Context, id int64, now time.Time) error {
	return s.exec(ctx, `UPDATE events SET status = ?, attempts = attempts + 1, last_error = '', lease_until = 0, updated_at = ? WHERE id = ?`,
		StatusDelivered, now.UnixMilli(), id)
}

// MarkFailed records a failed attempt. The event goes back to pending at next,
// or to dead when dead is true.
func (s *Store) MarkFailed(ctx context.Context, id int64, reason string, next time.Time, dead bool, now time.Time) error {
	status := StatusPending
	if dead {
		status = StatusDead
	}
	return s.exec(ctx, `UPDATE events SET status = ?, attempts = attempts + 1, last_error = ?, next_attempt = ?, lease_until = 0, updated_at = ? WHERE id = ?`,
		status, reason, next.UnixMilli(), now.UnixMilli(), id)
}

// Requeue puts a dead (or delivered) event back in the queue with a fresh attempt count.
func (s *Store) Requeue(ctx context.Context, id int64, now time.Time) error {
	res, err := s.db.ExecContext(ctx, `UPDATE events SET status = ?, attempts = 0, next_attempt = ?, lease_until = 0, updated_at = ? WHERE id = ? AND status IN (?, ?)`,
		StatusPending, now.UnixMilli(), now.UnixMilli(), id, StatusDead, StatusDelivered)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// ErrNotFound means no event matched.
var ErrNotFound = errors.New("event not found or not replayable")

// Get returns one event.
func (s *Store) Get(ctx context.Context, id int64) (Event, error) {
	e, err := scan(s.db.QueryRowContext(ctx, selectCols+` WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return e, ErrNotFound
	}
	return e, err
}

// List returns the newest events, optionally filtered by status.
func (s *Store) List(ctx context.Context, status string, limit int) ([]Event, error) {
	q, args := selectCols, []any{}
	if status != "" {
		q += ` WHERE status = ?`
		args = append(args, status)
	}
	q += ` ORDER BY id DESC LIMIT ?`
	args = append(args, limit)
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Event{}
	for rows.Next() {
		e, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// Counts returns the number of events per status.
func (s *Store) Counts(ctx context.Context) (map[string]int, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT status, COUNT(*) FROM events GROUP BY status`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{StatusPending: 0, StatusDelivering: 0, StatusDelivered: 0, StatusDead: 0}
	for rows.Next() {
		var st string
		var n int
		if err := rows.Scan(&st, &n); err != nil {
			return nil, err
		}
		out[st] = n
	}
	return out, rows.Err()
}

func (s *Store) exec(ctx context.Context, q string, args ...any) error {
	_, err := s.db.ExecContext(ctx, q, args...)
	return err
}

const cols = `id, source, external_id, topic, payload, status, attempts, next_attempt, last_error, created_at, updated_at`
const selectCols = `SELECT ` + cols + ` FROM events`

type scanner interface{ Scan(...any) error }

func scan(r scanner) (Event, error) {
	var e Event
	var next, created, updated int64
	err := r.Scan(&e.ID, &e.Source, &e.ExternalID, &e.Topic, &e.Payload, &e.Status, &e.Attempts, &next, &e.LastError, &created, &updated)
	e.NextAttempt = time.UnixMilli(next).UTC()
	e.CreatedAt = time.UnixMilli(created).UTC()
	e.UpdatedAt = time.UnixMilli(updated).UTC()
	return e, err
}
