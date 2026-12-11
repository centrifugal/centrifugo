package pgoutbox

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// TestNotifier_WakesEveryWorker runs several idle workers and sends one
// notification. Every worker must wake: the notification does not say whose
// rows arrived, so a worker left asleep would deliver them only after its
// PollInterval.
func TestNotifier_WakesEveryWorker(t *testing.T) {
	const workers = 8
	notifier := NewNotifier(workers)

	calls := make([]atomic.Int32, workers)
	closeCh := make(chan struct{})
	dones := make([]<-chan struct{}, workers)
	for i := 0; i < workers; i++ {
		w := newTestWorker(func(ctx context.Context, _ *pgxpool.Pool, _ int64, _ []int) (int, int64, error) {
			calls[i].Add(1)
			return 0, 0, nil
		})
		w.PollInterval = 10 * time.Second // long enough that only the notifier can wake it
		w.NotifyCh = notifier.C(i)
		dones[i] = runWorkerAsync(context.Background(), closeCh, w)
	}

	waitCalls := func(want int32, what string) {
		t.Helper()
		deadline := time.Now().Add(testRunTimeout)
		for time.Now().Before(deadline) {
			reached := 0
			for i := range calls {
				if calls[i].Load() >= want {
					reached++
				}
			}
			if reached == workers {
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
		for i := range calls {
			if got := calls[i].Load(); got < want {
				t.Errorf("worker %d: %s: %d ProcessBatch calls, want at least %d", i, what, got, want)
			}
		}
		t.FailNow()
	}

	waitCalls(1, "initial drain")
	notifier.Notify()
	waitCalls(2, "after one notification")

	close(closeCh)
	for _, done := range dones {
		expectReturn(t, done)
	}
}

func TestNotifier_NilIsInert(t *testing.T) {
	var notifier *Notifier
	if ch := notifier.C(0); ch != nil {
		t.Fatalf("nil Notifier returned a non-nil channel")
	}
	notifier.Notify() // must not panic
}

func TestNotifier_NotifyDoesNotBlock(t *testing.T) {
	notifier := NewNotifier(2)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 100; i++ {
			notifier.Notify() // nobody receives
		}
	}()
	select {
	case <-done:
	case <-time.After(testRunTimeout):
		t.Fatal("Notify blocked with no receiver")
	}
}
