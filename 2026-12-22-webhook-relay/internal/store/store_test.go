package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func open(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func TestInsertDedupes(t *testing.T) {
	s, ctx, now := open(t), context.Background(), time.Now()
	a, dup, err := s.Insert(ctx, "shopify", "wh-1", "orders/create", []byte(`{}`), now)
	if err != nil || dup {
		t.Fatalf("first insert: dup=%v err=%v", dup, err)
	}
	b, dup, err := s.Insert(ctx, "shopify", "wh-1", "orders/create", []byte(`{"changed":true}`), now)
	if err != nil || !dup || b.ID != a.ID {
		t.Fatalf("second insert: dup=%v id=%d/%d err=%v", dup, b.ID, a.ID, err)
	}
	// Same id from another source is a different event.
	if _, dup, _ := s.Insert(ctx, "stripe", "wh-1", "", []byte(`{}`), now); dup {
		t.Fatal("cross-source collision")
	}
}

func TestClaimLeaseAndRecovery(t *testing.T) {
	s, ctx, now := open(t), context.Background(), time.Now()
	for _, id := range []string{"a", "b", "c"} {
		s.Insert(ctx, "x", id, "", []byte(`{}`), now)
	}
	got, err := s.ClaimDue(ctx, 2, now)
	if err != nil || len(got) != 2 {
		t.Fatalf("claim: n=%d err=%v", len(got), err)
	}
	if again, _ := s.ClaimDue(ctx, 10, now); len(again) != 1 {
		t.Fatalf("leased events were claimed twice: got %d", len(again))
	}
	// After the lease runs out, a crashed worker's events come back.
	later, _ := s.ClaimDue(ctx, 10, now.Add(s.Lease+time.Second))
	if len(later) != 3 {
		t.Fatalf("expected 3 expired leases, got %d", len(later))
	}
}

func TestFailRetryDeadAndRequeue(t *testing.T) {
	s, ctx, now := open(t), context.Background(), time.Now()
	e, _, _ := s.Insert(ctx, "x", "1", "", []byte(`{}`), now)
	s.ClaimDue(ctx, 1, now)
	s.MarkFailed(ctx, e.ID, "503", now.Add(time.Minute), false, now)
	if got, _ := s.ClaimDue(ctx, 1, now); len(got) != 0 {
		t.Fatal("claimed before backoff elapsed")
	}
	got, _ := s.ClaimDue(ctx, 1, now.Add(2*time.Minute))
	if len(got) != 1 || got[0].Attempts != 1 {
		t.Fatalf("retry claim: %+v", got)
	}
	s.MarkFailed(ctx, e.ID, "400", now, true, now)
	if ev, _ := s.Get(ctx, e.ID); ev.Status != StatusDead || ev.LastError != "400" {
		t.Fatalf("not dead: %+v", ev)
	}
	if err := s.Requeue(ctx, e.ID, now); err != nil {
		t.Fatal(err)
	}
	if ev, _ := s.Get(ctx, e.ID); ev.Status != StatusPending || ev.Attempts != 0 {
		t.Fatalf("requeue: %+v", ev)
	}
	if err := s.Requeue(ctx, e.ID, now); err != ErrNotFound {
		t.Fatalf("requeue of pending event: %v", err)
	}
	counts, _ := s.Counts(ctx)
	if counts[StatusPending] != 1 {
		t.Fatalf("counts: %v", counts)
	}
}
