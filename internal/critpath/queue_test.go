package critpath

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
)

func hold(t *testing.T, q *Queue) {
	t.Helper()
	if err := q.Acquire(t.Context(), 0); err != nil {
		t.Fatal(err)
	}
}

func enqueue(t *testing.T, q *Queue, ctx context.Context, rank int64) <-chan error {
	t.Helper()
	result := make(chan error, 1)
	go func() { result <- q.Acquire(ctx, rank) }()
	synctest.Wait()
	select {
	case err := <-result:
		t.Fatalf("acquisition completed on a full queue: %v", err)
	default:
	}
	return result
}

func grant(t *testing.T, q *Queue, result <-chan error) {
	t.Helper()
	q.Release()
	synctest.Wait()
	select {
	case err := <-result:
		if err != nil {
			t.Fatal(err)
		}
	default:
		t.Fatal("expected waiter did not receive the slot")
	}
}

func TestQueueGrantsByRankThenArrival(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		q := NewQueue(2)
		hold(t, q)
		hold(t, q)
		low := enqueue(t, q, t.Context(), 1)
		first := enqueue(t, q, t.Context(), 9)
		second := enqueue(t, q, t.Context(), 9)
		grant(t, q, first)
		grant(t, q, second)
		grant(t, q, low)
		q.Release()
		q.Release()
	})
}

func TestQueueBoundsOvertaking(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		q := NewQueue(1)
		hold(t, q)
		low := enqueue(t, q, t.Context(), 1)
		for range MaxBypass {
			grant(t, q, enqueue(t, q, t.Context(), 2))
		}
		last := enqueue(t, q, t.Context(), 2)
		grant(t, q, low)
		grant(t, q, last)
		q.Release()
	})
}

func TestQueueCancellationReturnsTheSlot(t *testing.T) {
	for _, race := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			q := NewQueue(1)
			hold(t, q)
			ctx, cancel := context.WithCancel(t.Context())
			high := enqueue(t, q, ctx, 9)
			low := enqueue(t, q, t.Context(), 1)
			cancel()
			if race {
				q.Release()
			}
			err := <-high
			if err != nil && !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
			if !race && err == nil {
				t.Fatal("cancelled waiter acquired a held slot")
			}
			if !race || err == nil {
				q.Release()
			}
			if err := <-low; err != nil {
				t.Fatal(err)
			}
			q.Release()
			if q.free != 1 || len(q.waiting) != 0 {
				t.Fatalf("free=%d waiting=%d", q.free, len(q.waiting))
			}
		})
	}
}
