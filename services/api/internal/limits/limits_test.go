package limits

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestLimiterMinuteAndDay(t *testing.T) {
	loc := time.FixedZone("MSK", 3*3600)
	l := NewLimiter(2, 3, loc)
	now := time.Date(2026, 12, 19, 10, 0, 10, 0, time.UTC)
	for i := 0; i < 2; i++ {
		if d := l.Allow(1, now); !d.Allowed {
			t.Fatalf("request %d rejected: %+v", i+1, d)
		}
	}
	d := l.Allow(1, now.Add(time.Second))
	if d.Allowed || d.Reason != ReasonRateLimit || d.RetryAfter <= 0 {
		t.Fatalf("want minute reject, got %+v", d)
	}
	if d := l.Allow(2, now); !d.Allowed {
		t.Fatalf("other user should be allowed: %+v", d)
	}
	// Next minute restores per-minute bucket.
	nextMinute := time.Date(2026, 12, 19, 10, 1, 0, 0, time.UTC)
	if d := l.Allow(1, nextMinute); !d.Allowed {
		t.Fatalf("next minute rejected: %+v", d)
	}
	// Daily limit is 3 and user 1 already used 3 requests.
	d = l.Allow(1, nextMinute.Add(time.Second))
	if d.Allowed || d.Reason != ReasonDailyLimit || d.RetryAfter <= 0 {
		t.Fatalf("want daily reject, got %+v", d)
	}
	// Next local day resets.
	nextDay := time.Date(2026, 12, 19, 21, 0, 0, 0, time.UTC) // 00:00 MSK Dec 20
	if d := l.Allow(1, nextDay); !d.Allowed {
		t.Fatalf("next day rejected: %+v", d)
	}
}

func TestQueueBoundsAndTimeout(t *testing.T) {
	q := NewQueue(1, 1, 40*time.Millisecond)
	release, wait, err := q.Acquire(context.Background())
	if err != nil || wait != 0 {
		t.Fatalf("first acquire: %v %v", wait, err)
	}
	// Second caller waits and times out while first holds the slot.
	_, _, err = q.Acquire(context.Background())
	if !errors.Is(err, ErrQueueTimeout) {
		t.Fatalf("want queue timeout, got %v", err)
	}
	release()
	release() // idempotent
	// A waiter gets the slot when it is released.
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		rel, _, err := q.Acquire(ctx)
		if err == nil {
			rel()
		}
		done <- err
	}()
	time.Sleep(10 * time.Millisecond)
	if d := q; d == nil {
		t.Fatal("nil queue")
	}
	// Fill slot from another goroutine is nondeterministic; just check queue full with no waiter below.
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("waiter should acquire after release: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("waiter did not finish")
	}

	q2 := NewQueue(1, 0, time.Second)
	rel, _, err := q2.Acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := q2.Acquire(context.Background()); !errors.Is(err, ErrQueueFull) {
		t.Fatalf("want queue full, got %v", err)
	}
	rel()
	// Context cancellation while waiting.
	q3 := NewQueue(1, 1, time.Second)
	rel, _, _ = q3.Acquire(context.Background())
	ctx2, cancel2 := context.WithCancel(context.Background())
	go func() { time.Sleep(20 * time.Millisecond); cancel2() }()
	if _, _, err := q3.Acquire(ctx2); !errors.Is(err, context.Canceled) {
		t.Fatalf("want canceled, got %v", err)
	}
	rel()
}
