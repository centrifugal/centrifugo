package pgoutbox

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
)

func TestEmptyReadRetry_Series(t *testing.T) {
	const poll = time.Minute
	r := emptyReadRetry{first: time.Millisecond, limit: 10 * time.Millisecond}
	require.Equal(t, poll, r.idleWait(poll), "no series before a notification")

	r.notified()
	var waits []time.Duration
	for r.idleWait(poll) != poll {
		waits = append(waits, r.idleWait(poll))
		r.waited()
	}
	// 1+2+4 = 7ms; another 8ms would make 15ms, over the 10ms limit.
	require.Equal(t, []time.Duration{time.Millisecond, 2 * time.Millisecond, 4 * time.Millisecond}, waits)

	r.notified()
	r.waited()
	require.Equal(t, 2*time.Millisecond, r.idleWait(poll))
	r.notified()
	require.Equal(t, time.Millisecond, r.idleWait(poll), "a notification starts over")
	r.waited()
	r.found()
	require.Equal(t, time.Millisecond, r.idleWait(poll), "rows found start a running series over")

	idle := emptyReadRetry{first: time.Millisecond, limit: 10 * time.Millisecond}
	idle.found()
	require.Equal(t, poll, idle.idleWait(poll), "rows found by a regular poll start no series")

	disabled := emptyReadRetry{limit: 10 * time.Millisecond}
	disabled.notified()
	require.Equal(t, poll, disabled.idleWait(poll))
}

// laggingRows is a ProcessBatch whose row, once added, is found only by the
// lag-th read after it: a replica which replays it late.
type laggingRows struct {
	calls     atomic.Int32
	pending   atomic.Bool
	lag       atomic.Int32
	delivered atomic.Bool
}

func (l *laggingRows) process(context.Context, *pgxpool.Pool, int64, []int) (int, int64, error) {
	l.calls.Add(1)
	if !l.pending.Load() {
		return 0, 0, nil
	}
	if l.lag.Add(-1) > 0 {
		return 0, 0, nil
	}
	l.pending.Store(false)
	l.delivered.Store(true)
	return 1, 1, nil
}

func runLaggingWorker(t *testing.T, retryDelay time.Duration) (*laggingRows, chan<- struct{}) {
	t.Helper()
	rows := &laggingRows{}
	notifyCh := make(chan struct{}, 1)
	w := newTestWorker(rows.process)
	w.PollInterval = time.Minute // only the notification and the retries can read within the test
	w.NotifyCh = notifyCh
	w.EmptyReadRetryDelay = retryDelay
	closeCh := make(chan struct{})
	done := runWorkerAsync(context.Background(), closeCh, w)
	t.Cleanup(func() {
		close(closeCh)
		expectReturn(t, done)
	})
	require.Eventually(t, func() bool { return rows.calls.Load() >= 1 },
		testRunTimeout, time.Millisecond, "no initial drain")
	return rows, notifyCh
}

// A row the first reads after the notification don't find yet is read by
// the retries, long before the poll interval.
func TestWorker_EmptyReadRetryReadsLateRow(t *testing.T) {
	rows, notifyCh := runLaggingWorker(t, time.Millisecond)
	rows.lag.Store(4)
	rows.pending.Store(true)
	notifyCh <- struct{}{}
	require.Eventually(t, rows.delivered.Load, testRunTimeout, time.Millisecond,
		"the retries did not read the late row")
}

// Without EmptyReadRetryDelay, an empty read after the notification waits
// for the poll interval.
func TestWorker_NoEmptyReadRetryByDefault(t *testing.T) {
	rows, notifyCh := runLaggingWorker(t, 0)
	rows.lag.Store(2)
	rows.pending.Store(true)
	notifyCh <- struct{}{}
	require.Eventually(t, func() bool { return rows.calls.Load() >= 2 },
		testRunTimeout, time.Millisecond, "no read after the notification")
	require.Never(t, rows.delivered.Load, 200*time.Millisecond, 10*time.Millisecond,
		"read again before the poll interval")
}

// scriptedReads is a ProcessBatch which, once armed, answers the reads from
// a script: the number of rows each read finds, then none.
type scriptedReads struct {
	calls  atomic.Int32
	armed  atomic.Bool
	script []int
	next   atomic.Int32
	found  atomic.Int32
}

func (s *scriptedReads) process(context.Context, *pgxpool.Pool, int64, []int) (int, int64, error) {
	s.calls.Add(1)
	if !s.armed.Load() {
		return 0, 0, nil
	}
	i := int(s.next.Add(1)) - 1
	if i >= len(s.script) || s.script[i] == 0 {
		return 0, 0, nil
	}
	n := s.found.Add(int32(s.script[i]))
	return s.script[i], int64(n), nil
}

// Two rows of one shard commit together: their notifications coalesce into
// one wakeup, and the replica has replayed only the first when the worker
// reads. The second must still be read by the retries, not after the poll
// interval.
func TestWorker_EmptyReadRetryReadsSecondCoalescedRow(t *testing.T) {
	// Read 1 finds row A, read 2 finds nothing (A's drain ends), reads 3-4
	// find nothing (B not replayed yet), read 5 finds B.
	reads := &scriptedReads{script: []int{1, 0, 0, 0, 1}}
	notifyCh := make(chan struct{}, 1)
	w := newTestWorker(reads.process)
	w.PollInterval = time.Minute
	w.NotifyCh = notifyCh
	w.EmptyReadRetryDelay = time.Millisecond
	closeCh := make(chan struct{})
	done := runWorkerAsync(context.Background(), closeCh, w)
	t.Cleanup(func() {
		close(closeCh)
		expectReturn(t, done)
	})
	require.Eventually(t, func() bool { return reads.calls.Load() >= 1 },
		testRunTimeout, time.Millisecond, "no initial drain")

	reads.armed.Store(true)
	notifyCh <- struct{}{}
	require.Eventually(t, func() bool { return reads.found.Load() == 2 },
		testRunTimeout, time.Millisecond, "the second row was not read by the retries")
}
